package persona.spacepro.state

import android.content.Context
import android.net.Network
import android.view.View
import kotlinx.coroutines.CompletableDeferred
import kotlinx.coroutines.CoroutineDispatcher
import kotlinx.coroutines.CoroutineScope
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.SupervisorJob
import kotlinx.coroutines.flow.Flow
import kotlinx.coroutines.flow.MutableStateFlow
import kotlinx.coroutines.flow.StateFlow
import kotlinx.coroutines.flow.asStateFlow
import kotlinx.coroutines.flow.distinctUntilChanged
import kotlinx.coroutines.flow.map
import kotlinx.coroutines.flow.update
import kotlinx.coroutines.isActive
import kotlinx.coroutines.launch
import kotlinx.serialization.json.JsonObject
import persona.core.contracts.CoreText
import persona.core.contracts.HubScope
import persona.core.contracts.ImageLimits
import persona.core.contracts.ImageLimitsTable
import persona.core.contracts.Interaction
import persona.core.contracts.Item
import persona.core.contracts.Machine
import persona.core.contracts.Resolution
import persona.core.contracts.ServerEvent
import persona.core.contracts.Session
import persona.core.domain.sort.canSend
import persona.core.contracts.SessionKey
import persona.core.contracts.SessionReviewRequest
import persona.core.contracts.TerminalControlEvent
import persona.core.contracts.TerminalEvent
import persona.core.contracts.api.AgentLauncher
import persona.core.contracts.api.AssistantSearchResult
import persona.core.contracts.api.ChatComposerService
import persona.core.contracts.api.ChatTransport
import persona.core.contracts.api.ConnectionState
import persona.core.contracts.api.InboxAssistantTransport
import persona.core.contracts.api.ItemsErrorKind
import persona.core.contracts.api.KnowledgeKind
import persona.core.contracts.api.MessageTransport
import persona.core.contracts.api.ResolveOutcome
import persona.core.contracts.api.ReviewApi
import persona.core.contracts.api.SshHostKey
import persona.core.contracts.api.TasksApi
import persona.core.contracts.api.SessionGitMergeMethod
import persona.core.contracts.api.SessionGitStashEntry
import persona.core.contracts.api.SessionGitStashOp
import persona.core.contracts.api.TerminalSize
import persona.core.contracts.api.TerminalTransport
import persona.core.contracts.api.UsageDay
import persona.core.domain.answer.AnswerAction
import persona.core.domain.answer.AnswerDraft
import persona.core.hub.HubWebViewAuth
import persona.core.hub.PairedHub
import persona.spacepro.hooks.PicoOsHooks
import persona.spacepro.i18n.SpatialLocale
import persona.spacepro.pairing.ParsedPairingInput
import persona.spacepro.pairing.QrPairingScanActivity
import persona.spacepro.photo.PhotoCaptureActivity
import persona.spacepro.photo.PhotoFailure
import persona.spacepro.remote.DemoWebAssetServer
import persona.spacepro.remote.ScreenPhase
import persona.spacepro.tunnel.SpaceProSshTunnel
import persona.spacepro.tunnel.SpaceProTunnelStore
import persona.spacepro.tunnel.SshTunnelForm
import persona.spacepro.ui.NativeSpatialWorkbenchDestinations
import java.io.File

/**
 * Facade state holder coordinating Persona's native PICO Space Pro multi-window cockpit.
 * Delegates lifecycle, transport, streaming, messaging, parity, knowledge, review, terminal,
 * photo, and dictation responsibilities to focused internal coordinators sharing [SpatialHubRuntime]
 * strictly under the canonical lock hierarchy (`hubStorageLock -> terminalGridsLock`).
 */
class SpatialAppController(
    private val scope: CoroutineScope = CoroutineScope(SupervisorJob() + Dispatchers.IO),
) {
    private val _state = MutableStateFlow(SpatialUiState())
    val state: StateFlow<SpatialUiState> = _state.asStateFlow()

    /** Strictly session-scoped terminal snapshot stream suppressing unrelated session/draft/parity churn. */
    fun terminalSnapshotFlow(sessionKey: SessionKey): Flow<TerminalSnapshot?> =
        state.map { it.terminalSnapshots[sessionKey] }.distinctUntilChanged()

    private val runtime = SpatialHubRuntime()

    /** Injectable override for deterministic unit tests of SpacePro independent session reviews. */
    internal var reviewApiOverride: ReviewApi?
        get() = runtime.reviewApiOverride
        set(value) { runtime.reviewApiOverride = value }

    /** Injectable override for deterministic unit tests of Saved Prompts. */
    internal var savedPromptsApiOverride: persona.core.contracts.api.SavedPromptsApi?
        get() = savedPromptsCoordinator.apiOverride
        set(value) { savedPromptsCoordinator.apiOverride = value }

    /** Injectable manager-scoped factory override for deterministic multi-assistant Saved Prompts tests. */
    internal var savedPromptsApiFactoryOverride: ((manager: String?) -> persona.core.contracts.api.SavedPromptsApi?)?
        get() = savedPromptsCoordinator.apiFactoryOverride
        set(value) { savedPromptsCoordinator.apiFactoryOverride = value }

    /** Injectable override for deterministic unit tests of Starred Messages. */
    internal var starredMessagesApiOverride: persona.core.contracts.api.StarredMessagesApi?
        get() = starredMessagesCoordinator.apiOverride
        set(value) { starredMessagesCoordinator.apiOverride = value }

    /** Injectable manager-scoped factory override for deterministic multi-assistant Starred Messages tests. */
    internal var starredMessagesApiFactoryOverride: ((manager: String?) -> persona.core.contracts.api.StarredMessagesApi?)?
        get() = starredMessagesCoordinator.apiFactoryOverride
        set(value) { starredMessagesCoordinator.apiFactoryOverride = value }
    /** Injectable override for deterministic unit tests of Agent lifecycle operations. */
    internal var agentOperationsOverride: persona.core.contracts.api.AgentOperations?
        get() = agentLifecycleCoordinator.agentOperationsOverride
        set(value) { agentLifecycleCoordinator.agentOperationsOverride = value }

    /** Injectable override for deterministic unit tests of Agent session archives. */
    internal var agentArchivesOverride: persona.core.contracts.api.AgentArchives?
        get() = agentLifecycleCoordinator.agentArchivesOverride
        set(value) { agentLifecycleCoordinator.agentArchivesOverride = value }

    /** Bounded backoff delays (ms) for `/items` tail-load recovery (#22336); injectable for fast tests. */
    internal var itemsAutoRetryDelaysMs: LongArray
        get() = sessionStreamCoordinator.itemsAutoRetryDelaysMs
        set(value) { sessionStreamCoordinator.itemsAutoRetryDelaysMs = value }

    /** The headset's SSH tunnel: its route and device key, and the tunnels pairing and the live connection go through. */
    private val sshTunnel = SpaceProSshTunnel().also { tunnel ->
        tunnel.onRouteChanged = { connectionCoordinator.applySshRoute() }
    }

    /** Settings › Connection › SSH tunnel, with the tunnel's status. */
    val sshTunnelView: Flow<SshTunnelForm> get() = sshTunnel.view

    private val assistantDefaultManagerDiscovery = SpatialDefaultManagerDiscovery(_state).also {
        runtime.defaultManagerDiscovery = it
    }

    private val parityCoordinator: SpatialParityCoordinator = SpatialParityCoordinator(
        hubStorageLock = runtime.hubStorageLock,
        state = _state,
        defaultScope = scope,
        currentGenLocked = { runtime.lifecycleGen },
        activeScopeLocked = { runtime.hubCoroutineScope },
        activeLiveConnectionLocked = { runtime.activeLiveConnection },
        activeDemoHubLocked = { runtime.activeDemoHub },
        activeChatTransportLocked = { runtime.activeChatTransport },
        activeInboxTransportLocked = { runtime.activeInboxTransport },
        activeTasksApiLocked = { runtime.activeTasksApi },
        activeExtensionManagementLocked = { runtime.activeExtensionManagement },
        activeTokenLocked = { runtime.activeToken },
        activeHubUrlLocked = { runtime.activeHubUrl },
        isCurrentHubGen = runtime::isCurrentHubGen,
        isCurrentLiveConnection = runtime::isCurrentLiveConnection,
        onSelectAssistantSession = { key, expectedHubGen, departedKey ->
            sessionStreamCoordinator.selectAssistantSession(key, expectedHubGen, departedKey)
        },
        onInvalidateMetricsHistoryLocked = { machineMetricsCoordinator.clearLocked() },
        onDefaultManagerModulesLocked = { connectionCoordinator.onHubModulesLocked(it) },
        onNextTelemetryOrderSeqLocked = { machineMetricsCoordinator.nextTelemetryOrderSeqLocked() },
        onBeginDashboardTelemetryLocked = { dashboardOrderSeq ->
            machineMetricsCoordinator.onBeginDashboardTelemetryLocked(dashboardOrderSeq)
        },
        onFinishDashboardTelemetryLocked = { dashboardOrderSeq ->
            machineMetricsCoordinator.onFinishDashboardTelemetryLocked(dashboardOrderSeq)
        },
        onHasTrackedDashboardTelemetryLocked = { dashboardOrderSeq ->
            machineMetricsCoordinator.hasTrackedDashboardTelemetryLocked(dashboardOrderSeq)
        },
        onIsDashboardMachineOwnerContinuousLocked = { machineId, dashboardOrderSeq, requireTracked ->
            machineMetricsCoordinator.isDashboardMachineOwnerContinuousLocked(
                machineId = machineId,
                dashboardOrderSeq = dashboardOrderSeq,
                requireTracked = requireTracked,
            )
        },
        onRecordTelemetryOwnersLocked = { machineIds ->
            machineMetricsCoordinator.recordTelemetryOwnersLocked(machineIds)
        },
        onCanApplyGlobalMetricsUnsupportedLocked = { dashboardOrderSeq ->
            machineMetricsCoordinator.canApplyGlobalMetricsUnsupportedLocked(dashboardOrderSeq)
        },
        onDeferGlobalMetricsUnsupportedLocked = { dashboardOrderSeq ->
            machineMetricsCoordinator.deferGlobalMetricsUnsupportedLocked(dashboardOrderSeq)
        },
        onCanApplyDashboardHourForMachineLocked = { machineId, dashboardOrderSeq ->
            machineMetricsCoordinator.canApplyDashboardHourForMachineLocked(machineId, dashboardOrderSeq)
        },
        onCanApplyDashboardSampleForMachineLocked = { machineId, dashboardOrderSeq ->
            machineMetricsCoordinator.canApplyDashboardSampleForMachineLocked(machineId, dashboardOrderSeq)
        },
        onCanApplyDashboardUsageForMachineLocked = { machineId, dashboardOrderSeq ->
            machineMetricsCoordinator.canApplyDashboardUsageForMachineLocked(machineId, dashboardOrderSeq)
        },
        onCanOmitMachineInDashboardLocked = { machineId, dashboardOrderSeq ->
            machineMetricsCoordinator.canOmitMachineInDashboardLocked(machineId, dashboardOrderSeq)
        },
        onHasNewerInFlightHourHistoryForMachineLocked = { machineId, dashboardOrderSeq ->
            machineMetricsCoordinator.hasNewerInFlightHourHistoryForMachineLocked(machineId, dashboardOrderSeq)
        },
        onDashboardMetricsAppliedLocked = { presentIds, authoritativeHourIds, authoritativeSampleIds, authoritativeUsageIds, dashboardOrderSeq, invalidateOmitted, deferredEmptyHourClearIds, nonEmptyHourUpdatedIds, omittedKnownIds ->
            machineMetricsCoordinator.recordDashboardMetricsAppliedLocked(
                presentMachineIds = presentIds,
                authoritativeHourIds = authoritativeHourIds,
                authoritativeSampleIds = authoritativeSampleIds,
                authoritativeUsageIds = authoritativeUsageIds,
                dashboardOrderSeq = dashboardOrderSeq,
                invalidateOmitted = invalidateOmitted,
                deferredEmptyHourClearIds = deferredEmptyHourClearIds,
                nonEmptyHourUpdatedIds = nonEmptyHourUpdatedIds,
                omittedKnownIds = omittedKnownIds,
            )
        },
        onBeginExtensionsParityFetchLocked = { hubGen ->
            assistantGovernanceCoordinator.beginAuthoritativeExtensionsParityFetchLocked(hubGen)
        },
        onNextLiveObservationSeqLocked = { hubGen ->
            assistantDefaultManagerDiscovery.nextLiveObservationSeqLocked(hubGen)
        },
        onAuthoritativeExtensionsSyncedLocked = { hubGen, installedExtensions, fetchStartSeq, liveManagers, liveObsSeq, listingObsSeq ->
            assistantGovernanceCoordinator.onAuthoritativeInstalledExtensionsSyncedLocked(
                installedExtensions = installedExtensions,
                fetchStartSeq = fetchStartSeq,
                expectedHubGen = hubGen,
                liveConfirmedManagers = liveManagers,
                liveObsSeq = liveObsSeq,
            )
            // R48-P2-6: Close an open extension detail (e.g. a pack member removed remotely via pack uninstall) once
            // an authoritative live listing confirms it is absent on its live-confirmed manager!
            extensionsCoordinator.onAuthoritativeInstalledExtensionsSyncedLocked(
                expectedHubGen = hubGen,
                installedExtensions = installedExtensions,
                liveConfirmedManagers = liveManagers,
            )
            // R51-P1-3 / R52-P2-3 / R53-P2-3: Record positive installed-extension observations stamped with
            // `listingObsSeq` allocated immediately before `extMgmt.listing()` (AFTER `/managers` pre-probe!).
            extensionMarketsCoordinator.onInstalledExtensionsObservedLocked(
                expectedHubGen = hubGen,
                installedExtensions = installedExtensions,
                fetchStartObsSeq = listingObsSeq,
            )
        },
        onLegacyExtensionsSyncedLocked = { hubGen, installedExtensions, liveObsSeq ->
            extensionsCoordinator.onAuthoritativeInstalledExtensionsSyncedLocked(
                expectedHubGen = hubGen,
                installedExtensions = installedExtensions,
                liveConfirmedManagers = null,
            )
            extensionMarketsCoordinator.onInstalledExtensionsObservedLocked(
                expectedHubGen = hubGen,
                installedExtensions = installedExtensions,
                fetchStartObsSeq = liveObsSeq,
            )
        },
        onConcreteParityObservedLocked = { hubGen ->
            extensionMarketsCoordinator.onOwnerlessDetailInvalidatedLocked(hubGen)
        },
        onSnapshotTodoMutationSeqsLocked = { todosCoordinator.snapshotTodoMutationSeqsLocked() },
        onCurrentTodoMutationSeqLocked = { todoId -> todosCoordinator.currentTodoMutationSeqLocked(todoId) },
        onSnapshotTodoHydrationSeqsLocked = { todosCoordinator.snapshotTodoHydrationSeqsLocked() },
        onCurrentTodoHydrationSeqLocked = { todoId -> todosCoordinator.currentTodoHydrationSeqLocked(todoId) },
        onCurrentTodoHydratedCacheVersionLocked = { todoId -> todosCoordinator.currentTodoHydratedCacheVersionLocked(todoId) },
        onNoteTodoMutatedLocked = { todoId -> todosCoordinator.noteExternalTodoMutationLocked(todoId) },
        onCurrentTodoInvalidationGenLocked = { todoId -> todosCoordinator.currentTodoInvalidationGenLocked(todoId) },
        onInvalidateTodoDetailReadLocked = { todoId -> todosCoordinator.invalidateTodoDetailReadLocked(todoId) },
        onCancelSupersededDetailReadLocked = { todoId -> todosCoordinator.cancelSupersededDetailReadLocked(todoId) },
        defaultManagerDiscovery = assistantDefaultManagerDiscovery,
    )

    private val knowledgeAndFilesCoordinator = SpatialKnowledgeAndFilesCoordinator(
        hubStorageLock = runtime.hubStorageLock,
        state = _state,
        defaultScope = scope,
        currentGenLocked = { runtime.lifecycleGen },
        activeScopeLocked = { runtime.hubCoroutineScope },
        activeLiveConnectionLocked = { runtime.activeLiveConnection },
        activeDemoHubLocked = { runtime.activeDemoHub },
        activeHubScopeLocked = { runtime.activeHubScope },
        activeTokenLocked = { runtime.activeToken },
        activeHubUrlLocked = { runtime.activeHubUrl },
        isCurrentLiveConnection = runtime::isCurrentLiveConnection,
    )

    private val sessionGitWriteCoordinator = SpatialSessionGitWriteCoordinator(
        hubStorageLock = runtime.hubStorageLock,
        state = _state,
        defaultScope = scope,
        currentGenLocked = { runtime.lifecycleGen },
        activeScopeLocked = { runtime.hubCoroutineScope },
        activeLiveConnectionLocked = { runtime.activeLiveConnection },
        activeDemoHubLocked = { runtime.activeDemoHub },
        onRefreshSessionFiles = { key, expectedGen ->
            knowledgeAndFilesCoordinator.refreshSessionFiles(key, expectedGen)
        },
        onInvalidateFilesRefreshLocked = { key ->
            knowledgeAndFilesCoordinator.invalidateSessionFilesRefreshLocked(key)
        },
    )

    private val transcriptMutationsCoordinator = SpatialTranscriptMutationsCoordinator(
        hubStorageLock = runtime.hubStorageLock,
        state = _state,
        defaultScope = scope,
        currentGenLocked = { runtime.lifecycleGen },
        activeScopeLocked = { runtime.hubCoroutineScope },
        activeLiveConnectionLocked = { runtime.activeLiveConnection },
        activeDemoHubLocked = { runtime.activeDemoHub },
        onRefreshSessionsAndItems = { key, expectedGen ->
            connectionCoordinator.requestLiveSnapshotRefresh(expectedGen) {}
            retrySessionItems(key, expectedHubGen = expectedGen)
        },
        onOpenForkedSession = { forkedKey, expectedGen ->
            openAgentInSubwindow(forkedKey, SubwindowTab.Chat, expectedHubGen = expectedGen)
        },
        // A confirmed withdrawal settles custody even if the original POST has yet to return.
        // Drop its retry identity so a late network error cannot put it back in the editor.
        onWithdrawalConfirmedLocked = { key, id -> messageSendCoordinator.onMessageDeliveredOrKeptLocked(key, id) },
        demoSessionOverrides = runtime.demoSessionOverrides,
        demoSyntheticItems = runtime.demoSyntheticItems,
        demoBranchTitleFormatter = { title ->
            runtime.appContext?.let { appCtx ->
                SpatialLocale.wrapContext(appCtx, _state.value.selectedLanguageTag)
                    .getString(persona.spacepro.R.string.spacepro_transcript_branch_title_fmt, title)
            } ?: "$title (branch)"
        },
    )

    private val assistantThreadsCoordinator = SpatialAssistantThreadsCoordinator(
        hubStorageLock = runtime.hubStorageLock,
        state = _state,
        defaultScope = scope,
        currentGenLocked = { runtime.lifecycleGen },
        activeScopeLocked = { runtime.hubCoroutineScope },
        activeLiveConnectionLocked = { runtime.activeLiveConnection },
        activeTokenLocked = { runtime.activeToken },
        activeHubUrlLocked = { runtime.activeHubUrl },
        activeDemoHubLocked = { runtime.activeDemoHub },
        demoSessionOverrides = runtime.demoSessionOverrides,
        demoSyntheticItems = runtime.demoSyntheticItems,
        onRefreshLiveSnapshot = { expectedGen ->
            connectionCoordinator.requestLiveSnapshotRefresh(expectedGen) {}
        },
        demoNewMainTitleProvider = {
            runtime.appContext?.let { appCtx ->
                SpatialLocale.wrapContext(appCtx, _state.value.selectedLanguageTag)
                    .getString(persona.spacepro.R.string.spacepro_assistant_threads_demo_new_main_title)
            } ?: "New main chat"
        },
    )

    private val assistantMemoryCoordinator = SpatialAssistantMemoryCoordinator(
        hubStorageLock = runtime.hubStorageLock,
        state = _state,
        defaultScope = scope,
        currentGenLocked = { runtime.lifecycleGen },
        activeScopeLocked = { runtime.hubCoroutineScope },
        activeLiveConnectionLocked = { runtime.activeLiveConnection },
        activeTokenLocked = { runtime.activeToken },
        activeHubUrlLocked = { runtime.activeHubUrl },
        activeDemoHubLocked = { runtime.activeDemoHub },
    )

    private val assistantRoutinesCoordinator = SpatialAssistantRoutinesCoordinator(
        hubStorageLock = runtime.hubStorageLock,
        state = _state,
        defaultScope = scope,
        currentGenLocked = { runtime.lifecycleGen },
        activeScopeLocked = { runtime.hubCoroutineScope },
        activeLiveConnectionLocked = { runtime.activeLiveConnection },
        activeTokenLocked = { runtime.activeToken },
        activeHubUrlLocked = { runtime.activeHubUrl },
        activeDemoHubLocked = { runtime.activeDemoHub },
        onOpenRunSession = { key, gen -> openAssistantThread(key, expectedHubGen = gen) },
    )

    private val assistantModelsCoordinator = SpatialAssistantModelsCoordinator(
        hubStorageLock = runtime.hubStorageLock,
        state = _state,
        defaultScope = scope,
        currentGenLocked = { runtime.lifecycleGen },
        activeScopeLocked = { runtime.hubCoroutineScope },
        activeLiveConnectionLocked = { runtime.activeLiveConnection },
        activeTokenLocked = { runtime.activeToken },
        activeHubUrlLocked = { runtime.activeHubUrl },
        activeDemoHubLocked = { runtime.activeDemoHub },
        defaultManagerDiscovery = assistantDefaultManagerDiscovery,
        seedSessionModelPickLocked = runtime::seedObservedSessionModelPickLocked,
        markLocalModelPickMutationLocked = runtime::markLocalModelPickMutationLocked,
        markLocalModelPickClearedLocked = runtime::markLocalModelPickClearedLocked,
        currentClearGuardFallbackLocked = runtime::currentClearGuardFallbackLocked,
        fenceInFlightSessionReconcilesLocked = runtime::fenceInFlightSessionReconcilesLocked,
        hasRetiredLauncherOnlyBeforeImageLocked = runtime::hasRetiredLauncherOnlyBeforeImageLocked,
        retireLawfulLauncherOnlyBeforeImagesLocked = runtime::retireLawfulLauncherOnlyBeforeImagesLocked,
        isStaleRetiredPreClearPickLocked = runtime::isPickStaleAgainstClearLocked,
        onClearConvergedLocked = runtime::clearRetiredBeforeImagePicksLocked,
        onWsOrInFlightClearConvergedLocked = runtime::clearRetiredBeforeImagePicksForWsConvergenceLocked,
        recordCommittedSessionModelPickLocked = runtime::recordCommittedSessionModelPickLocked,
        recordCommittedSessionModelPickWithGuardLocked = runtime::recordCommittedSessionModelPickWithGuardLocked,
        sessionModelPickEventSeqLocked = runtime::sessionModelPickEventSeqLocked,
        reconcileAuthoritativeSession = ::reconcileAuthoritativeSessionRow,
        reconcileClearedSession = ::reconcileClearedSessionRow,
        reconcileRestoredSession = ::reconcileRestoredSessionRow,
        sessionLocalMutationSeqLocked = runtime::localMutationPickSeqLocked,
        reconcileSessionWithOriginMutation = { hubGen, key, expectedManager, expectedEffectiveManager, expectedDefaultEpoch, expectedClearedPick, expectedSupersededPick, isClearReconcile, expectedMutationSeq ->
            runtime.reconcileAuthoritativeSessionRow(
                hubGen = hubGen,
                sessionKey = key,
                state = _state,
                expectedManager = expectedManager,
                expectedEffectiveManager = expectedEffectiveManager,
                expectedDefaultEpoch = expectedDefaultEpoch,
                defaultManagerDiscovery = assistantDefaultManagerDiscovery,
                validateManager = true,
                expectedClearedPick = expectedClearedPick,
                expectedSupersededPick = expectedSupersededPick,
                isClearReconcile = isClearReconcile,
                expectedMutationSeq = expectedMutationSeq,
            )
        },
        onDefaultManagerDiscoveryForbiddenLocked = { hubGen ->
            assistantGovernanceCoordinator.onExternalDiscoveryForbiddenLocked(hubGen)
        },
    )

    private val assistantGovernanceCoordinator = SpatialAssistantGovernanceCoordinator(
        hubStorageLock = runtime.hubStorageLock,
        state = _state,
        defaultScope = scope,
        currentGenLocked = { runtime.lifecycleGen },
        activeScopeLocked = { runtime.hubCoroutineScope },
        activeLiveConnectionLocked = { runtime.activeLiveConnection },
        activeTokenLocked = { runtime.activeToken },
        activeHubUrlLocked = { runtime.activeHubUrl },
        activeDemoHubLocked = { runtime.activeDemoHub },
        defaultManagerDiscovery = assistantDefaultManagerDiscovery,
        onInvalidateExtensionsAuthorityLocked = { parityCoordinator.invalidateExtensionsAuthorityLocked() },
        currentExtensionsAuthorityGenLocked = { parityCoordinator.currentExtensionsAuthorityGenLocked() },
        onRequestParityRefresh = { hubGen ->
            if (runtime.isCurrentHubGen(hubGen)) {
                parityCoordinator.refreshHubParity(coalesceIfActive = true)
            }
        },
        demoSkillCopyProvider = {
            runtime.appContext?.let { appCtx ->
                val localized = SpatialLocale.wrapContext(appCtx, _state.value.selectedLanguageTag)
                SpatialAssistantGovernanceModel.DemoCopy(
                    demoSkillBodyFmt = localized.getString(persona.spacepro.R.string.spacepro_gov_demo_skill_body_fmt),
                    demoSkillRefFmt = localized.getString(persona.spacepro.R.string.spacepro_gov_demo_skill_ref_fmt),
                )
            } ?: SpatialAssistantGovernanceModel.DemoCopy()
        },
    )

    private val savedPromptsCoordinator = SpatialSavedPromptsCoordinator(
        hubStorageLock = runtime.hubStorageLock,
        state = _state,
        defaultScope = scope,
        currentGenLocked = { runtime.lifecycleGen },
        activeScopeLocked = { runtime.hubCoroutineScope },
        activeLiveConnectionLocked = { runtime.activeLiveConnection },
        activeDemoHubLocked = { runtime.activeDemoHub },
        isCurrentHubGen = runtime::isCurrentHubGen,
    )

    private val knowledgeCoordinator: SpatialKnowledgeCoordinator = SpatialKnowledgeCoordinator(
        hubStorageLock = runtime.hubStorageLock,
        state = _state,
        defaultScope = scope,
        currentGenLocked = { runtime.lifecycleGen },
        activeScopeLocked = { runtime.hubCoroutineScope },
        activeLiveConnectionLocked = { runtime.activeLiveConnection },
        activeDemoHubLocked = { runtime.activeDemoHub },
        activeHubScopeLocked = { runtime.activeHubScope },
        activeTokenLocked = { runtime.activeToken },
        activeHubUrlLocked = { runtime.activeHubUrl },
        isCurrentLiveConnection = runtime::isCurrentLiveConnection,
    )

    private val extensionsCoordinator: SpatialExtensionsCoordinator = SpatialExtensionsCoordinator(
        hubStorageLock = runtime.hubStorageLock,
        state = _state,
        defaultScope = scope,
        currentGenLocked = { runtime.lifecycleGen },
        activeScopeLocked = { runtime.hubCoroutineScope },
        activeLiveConnectionLocked = { runtime.activeLiveConnection },
        activeDemoHubLocked = { runtime.activeDemoHub },
        activeExtensionManagementLocked = { runtime.activeExtensionManagement },
        onRequestExtensionsListRefresh = { hubGen ->
            if (runtime.isCurrentHubGen(hubGen)) refreshHubParity()
        },
        defaultManagerDiscovery = assistantDefaultManagerDiscovery,
        activeTokenLocked = { runtime.activeToken },
        activeHubUrlLocked = { runtime.activeHubUrl },
        onExtensionRowMutatedLocked = { hubGen ->
            if (runtime.lifecycleGen == hubGen) {
                parityCoordinator.recordExtensionRowMutationLocked()
            }
        },
        onOwnerlessDetailInvalidatedLocked = { hubGen ->
            extensionMarketsCoordinator.onOwnerlessDetailInvalidatedLocked(hubGen)
        },
        onExtensionNotFoundForOwner = { hubGen, extId, targetOwner ->
            extensionMarketsCoordinator.clearUninstallPromptIfMatching(hubGen, extId, targetOwner)
        },
    )

    private val extensionMarketsCoordinator: SpatialExtensionMarketsCoordinator = SpatialExtensionMarketsCoordinator(
        hubStorageLock = runtime.hubStorageLock,
        state = _state,
        defaultScope = scope,
        currentGenLocked = { runtime.lifecycleGen },
        activeScopeLocked = { runtime.hubCoroutineScope },
        activeLiveConnectionLocked = { runtime.activeLiveConnection },
        activeDemoHubLocked = { runtime.activeDemoHub },
        activeExtensionManagementLocked = { runtime.activeExtensionManagement },
        onExtensionsChanged = { hubGen ->
            if (runtime.isCurrentHubGen(hubGen)) {
                refreshHubParity()
                assistantGovernanceCoordinator.refreshForExtensionOperation(expectedHubGen = hubGen)
            }
        },
        onExtensionMutated = { hubGen, extId ->
            if (runtime.isCurrentHubGen(hubGen) && _state.value.extensions.selectedExtensionId == extId) {
                extensionsCoordinator.reloadSelectedExtension(expectedHubGen = hubGen)
            }
            assistantGovernanceCoordinator.onExtensionInstalledOrUpdated(extId, expectedHubGen = hubGen)
        },
        onExtensionMutatedForOwner = { hubGen, extId, targetOwner ->
            val extState = _state.value.extensions
            val selOwner = SpatialAssistantGovernanceModel.normalizeManager(
                extState.selectedDetail?.extension?.manager ?: extState.selectedExtensionManager,
            )
            val normTarget = SpatialAssistantGovernanceModel.normalizeManager(targetOwner)
            val ownerMatches = selOwner == null || normTarget == null || selOwner == normTarget
            val idMatches = extState.selectedExtensionId == extId ||
                extState.selectedDetail?.extension?.id == extId ||
                extState.selectedDetail?.extension?.upgrade?.let { it.renameTo == extId || it.marketId == extId } == true ||
                extState.selectedDetail?.extensionPack?.any { it.id == extId } == true
            if (runtime.isCurrentHubGen(hubGen) && idMatches && ownerMatches) {
                extensionsCoordinator.reloadSelectedExtension(expectedHubGen = hubGen)
            }
            // R37-P2-7: Carry concrete resolved owner through install/upgrade completions so manager A's install
            // never clears manager B's tombstone!
            assistantGovernanceCoordinator.onExtensionInstalledOrUpdated(
                extensionId = extId,
                expectedHubGen = hubGen,
                expectedOwner = targetOwner,
            )
        },
        // R44-P2-6 / R47-P2-6: Neutral operation cancellation (204/404/410) and remote install/upgrade completions
        // reload matching selected details (including renamed `old-id` details declaring `renameTo = new-id`!) ONLY,
        // never clearing Governance's uninstall tombstone before an actual install/authoritative listing confirms return!
        onExtensionDetailNeedsReload = { hubGen, extId, targetOwner ->
            val extState = _state.value.extensions
            val selOwner = SpatialAssistantGovernanceModel.normalizeManager(
                extState.selectedDetail?.extension?.manager ?: extState.selectedExtensionManager,
            )
            val normTarget = SpatialAssistantGovernanceModel.normalizeManager(targetOwner)
            val ownerMatches = selOwner == null || normTarget == null || selOwner == normTarget
            // R49-P2-13: Remote rename upgrades already emit both canonical & matching pre-rename IDs in
            // `remoteReloadDetails`, so match the selected ID directly to dispatch exactly ONE reload GET!
            val idMatches = extState.selectedExtensionId == extId ||
                extState.selectedDetail?.extension?.id == extId
            if (runtime.isCurrentHubGen(hubGen) && idMatches && ownerMatches) {
                extensionsCoordinator.reloadSelectedExtension(expectedHubGen = hubGen)
            }
        },
        onInvalidateOwnerlessSelectedDetailLocked = { hubGen ->
            extensionsCoordinator.invalidateOwnerlessDetailIfConcreteManagerLocked(hubGen)
        },
        onExtensionRowMutatedLocked = { hubGen ->
            if (runtime.lifecycleGen == hubGen) {
                parityCoordinator.recordExtensionRowMutationLocked()
            }
        },
        onExtensionUninstalled = { hubGen, extId ->
            // R51-P1-2 / R52-P1-2 / R52-P2-1: Record uninstall watermark and close ONLY exact/canonical matches;
            // pre-uninstall rename GETs resolving to `extId` are fenced via the uninstall watermark without ever
            // speculatively closing an independently installed package!
            if (runtime.isCurrentHubGen(hubGen)) {
                extensionsCoordinator.onExtensionUninstalledForOwner(
                    expectedHubGen = hubGen,
                    extensionId = extId,
                    targetOwner = null,
                )
            }
            // R21-P1-6: Immediately evict cached governance trust row on extension uninstall!
            assistantGovernanceCoordinator.onExtensionUninstalled(extId, expectedHubGen = hubGen)
        },
        onExtensionUninstalledForOwner = { hubGen, extId, targetOwner ->
            // R39-P1-2 / R47-P2-8 / R51-P1-2 / R52-P1-2 / R52-P2-1: Record owner-scoped uninstall watermark so any
            // delayed pre-uninstall canonical rename GET (local or remote, even across ManagersEvent!) cannot
            // resurrect `extId`, while never evicting an independently installed package based on `upgrade.renameTo`!
            if (runtime.isCurrentHubGen(hubGen)) {
                extensionsCoordinator.onExtensionUninstalledForOwner(
                    expectedHubGen = hubGen,
                    extensionId = extId,
                    targetOwner = targetOwner,
                )
            }
            // R21-P1-6 / R36-P2-4: Evict cached governance trust row strictly for the dispatch-captured owner!
            assistantGovernanceCoordinator.onExtensionUninstalled(
                extensionId = extId,
                expectedHubGen = hubGen,
                expectedOwner = targetOwner,
            )
        },
        defaultManagerDiscovery = assistantDefaultManagerDiscovery,
        activeTokenLocked = { runtime.activeToken },
        activeHubUrlLocked = { runtime.activeHubUrl },
    )

    private val todosCoordinator: SpatialTodosCoordinator = SpatialTodosCoordinator(
        hubStorageLock = runtime.hubStorageLock,
        state = _state,
        defaultScope = scope,
        currentGenLocked = { runtime.lifecycleGen },
        activeScopeLocked = { runtime.hubCoroutineScope },
        activeLiveConnectionLocked = { runtime.activeLiveConnection },
        activeDemoHubLocked = { runtime.activeDemoHub },
        activeTasksApiLocked = { runtime.activeTasksApi },
        onTodosChanged = { hubGen ->
            if (runtime.isCurrentHubGen(hubGen)) refreshHubParity()
        },
        onRelinquishOptimisticDoneLocked = { todoId ->
            parityCoordinator.relinquishOptimisticDoneLocked(todoId)
        },
    )

    private val inboxCoordinator: SpatialInboxCoordinator = SpatialInboxCoordinator(
        hubStorageLock = runtime.hubStorageLock,
        state = _state,
        defaultScope = scope,
        currentGenLocked = { runtime.lifecycleGen },
        activeScopeLocked = { runtime.hubCoroutineScope },
        activeLiveConnectionLocked = { runtime.activeLiveConnection },
        activeDemoHubLocked = { runtime.activeDemoHub },
        activeInboxTransportLocked = { runtime.activeInboxTransport },
        activeInboxActionsLocked = { runtime.activeInboxActionsTransport },
        onInboxChanged = { hubGen ->
            if (runtime.isCurrentHubGen(hubGen)) refreshHubParity()
        },
        onInboxAndTodosChanged = { hubGen ->
            if (runtime.isCurrentHubGen(hubGen)) refreshHubParity()
        },
    )

    private val worktreesCoordinator: SpatialWorktreesCoordinator = SpatialWorktreesCoordinator(
        hubStorageLock = runtime.hubStorageLock,
        state = _state,
        defaultScope = scope,
        currentGenLocked = { runtime.lifecycleGen },
        activeScopeLocked = { runtime.hubCoroutineScope },
        activeLiveConnectionLocked = { runtime.activeLiveConnection },
        activeDemoHubLocked = { runtime.activeDemoHub },
        activeHubScopeLocked = { runtime.activeHubId },
        activeTokenLocked = { runtime.activeToken },
        activeHubUrlLocked = { runtime.activeHubUrl },
    )

    private val portPreviewCoordinator: SpatialPortPreviewCoordinator = SpatialPortPreviewCoordinator(
        runtime = runtime,
        state = _state,
        demoStringsProvider = {
            val ctx = runtime.appContext?.let { SpatialLocale.wrapContext(it, _state.value.selectedLanguageTag) }
            if (ctx == null) {
                SpatialDemoPreviewStrings(
                    badge = "",
                    descriptionFmt = "%1\$s",
                    statusOk = "200",
                    hmrReady = "HMR",
                    defaultTitleFmt = ":%1\$d",
                )
            } else {
                SpatialDemoPreviewStrings(
                    badge = ctx.getString(persona.spacepro.R.string.spacepro_ports_demo_badge),
                    descriptionFmt = ctx.getString(persona.spacepro.R.string.spacepro_ports_demo_desc_fmt),
                    statusOk = ctx.getString(persona.spacepro.R.string.spacepro_ports_demo_status_ok),
                    hmrReady = ctx.getString(persona.spacepro.R.string.spacepro_ports_demo_hmr_ready),
                    defaultTitleFmt = ctx.getString(persona.spacepro.R.string.spacepro_ports_preview_title_fmt),
                )
            }
        },
        demoDefaultAppTitleProvider = {
            val ctx = runtime.appContext?.let { SpatialLocale.wrapContext(it, _state.value.selectedLanguageTag) }
            ctx?.getString(persona.spacepro.R.string.spacepro_ports_demo_title_app).orEmpty()
        },
    )

    private val computerPairingCoordinator: SpatialComputerPairingCoordinator = SpatialComputerPairingCoordinator(
        runtime = runtime,
        state = _state,
        onTerminalIncompatible = { hubGen, connection, route, socketGen, compat ->
            connectionCoordinator.recordTerminalIncompatibleFromHttp(
                hubGen = hubGen,
                connection = connection,
                expectedRoute = route,
                startSocketGen = socketGen,
                compat = compat,
            )
        },
        onRequestLiveRefresh = { hubGen ->
            val canRefresh = synchronized(runtime.hubStorageLock) {
                runtime.lifecycleGen == hubGen &&
                    (_state.value.workspaceMode as? WorkspaceMode.Live)?.connectionState != ConnectionState.Revoked &&
                    runtime.activeLiveConnection?.state?.value != ConnectionState.Revoked
            }
            if (canRefresh) {
                val testOverride = snapshotRefreshOverrideForTest
                if (testOverride != null) {
                    testOverride(hubGen, null)
                } else {
                    connectionCoordinator.requestLiveSnapshotRefresh(hubGen, null)
                }
            }
        },
        onPrepareLocalMachinesReconcileWithIndexLocked = { curState, nextMachines, prebuiltIndex ->
            val hubGen = runtime.lifecycleGen
            val portApply = portPreviewCoordinator.prepareMachinesReconcileLocked(
                machines = nextMachines,
                prebuiltIndex = prebuiltIndex,
            )
            // P1-01: Local pairing mutations MUST NEVER establish fresh socket-roster authority for
            // destructive machine management operations; preserve existing liveRemovalAuthorized independently!
            val mgmtDelta = machineManagementCoordinator.prepareMachinesReconcileLocked(
                expectedHubGen = hubGen,
                curState = curState,
                machines = nextMachines,
                sourceSocketGen = null,
                isFromEventStream = false,
                preserveLiveAuthority = true,
                prebuiltIndex = prebuiltIndex,
            )
            val telemetryDelta = machineMetricsCoordinator.prepareMachinesReconcileLocked(
                expectedHubGen = hubGen,
                current = curState,
                machines = nextMachines,
                prebuiltIndex = prebuiltIndex,
            )
            val apply: (SpatialUiState) -> SpatialUiState = { st ->
                val withMgmt = machineManagementCoordinator.applyMachinesReconcileDelta(st, mgmtDelta)
                val withTelemetry = machineMetricsCoordinator.applyMachinesReconcileDelta(withMgmt, telemetryDelta)
                portApply(withTelemetry)
            }
            apply
        },
        onAuthoritativePollMachinesWithIndexLocked = { hubGen, machines, sourceSocketGen, startRosterSeq, prebuiltIndex ->
            if (runtime.lifecycleGen == hubGen) {
                val _ = connectionCoordinator.reconcileLiveSnapshotLocked(
                    machines = machines,
                    sessions = null,
                    interactions = null,
                    sourceSocketGen = sourceSocketGen,
                    snapshotStartRosterSeq = startRosterSeq,
                    prebuiltMachineIndex = prebuiltIndex,
                )
            }
        },
        isExternalMachineMutationActiveLocked = { machineId ->
            machineManagementCoordinator.isRemovalActiveForMachineLocked(machineId) ||
                machineManagementCoordinator.isLiveRenameActiveForMachineLocked(machineId)
        },
        isExternalMachineNameReservedLocked = { normalizedName ->
            machineManagementCoordinator.isRemovalActiveForNameLocked(normalizedName) ||
                machineManagementCoordinator.isLiveRenameActiveForNameLocked(normalizedName)
        },
        externalReservedCanonicalNamesLocked = {
            machineManagementCoordinator.reservedExternalCanonicalNamesLocked()
        },
    )

    private val machineManagementCoordinator: SpatialMachineManagementCoordinator = SpatialMachineManagementCoordinator(
        hubStorageLock = runtime.hubStorageLock,
        state = _state,
        defaultScope = scope,
        currentGenLocked = { runtime.lifecycleGen },
        activeScopeLocked = { runtime.hubCoroutineScope },
        activeLiveConnectionLocked = { runtime.activeLiveConnection },
        activeDemoHubLocked = { runtime.activeDemoHub },
        currentMachinesRosterAuthoritySeqLocked = { runtime.machinesRosterAuthoritySeq },
        advanceMachinesRosterAuthoritySeqLocked = { runtime.machinesRosterAuthoritySeq += 1L },
        onReconcileMachinesLocked = runtime::reconcileMachinesForRemoteScreenLocked,
        onReconcileMachinesWithIndexLocked = { cur, machines, prebuiltIndex ->
            runtime.reconcileMachinesForRemoteScreenLocked(cur, machines, prebuiltIndex)
        },
        onPrepareLocalMachinesReconcileWithIndexLocked = { curState, nextMachines, sharedIndex ->
            val hubGen = runtime.lifecycleGen
            // P2-05(R31): Preserve existing pairing socket-roster authority during optimistic local renames
            // (exact counterpart to `machineManagementCoordinator.prepareMachinesReconcileLocked(preserveLiveAuthority = true)`).
            val pairingApply = computerPairingCoordinator.prepareMachinesReconcileLocked(
                machines = nextMachines,
                prebuiltIndex = sharedIndex,
                preserveLiveAuthority = true,
            )
            val portApply = portPreviewCoordinator.prepareMachinesReconcileLocked(
                machines = nextMachines,
                prebuiltIndex = sharedIndex,
            )
            val telemetryDelta = machineMetricsCoordinator.prepareMachinesReconcileLocked(
                expectedHubGen = hubGen,
                current = curState,
                machines = nextMachines,
                prebuiltIndex = sharedIndex,
            )
            val apply: (SpatialUiState) -> SpatialUiState = { st ->
                val withTelemetry = machineMetricsCoordinator.applyMachinesReconcileDelta(st, telemetryDelta)
                portApply(pairingApply(withTelemetry))
            }
            apply
        },
        onMachinesChanged = { hubGen ->
            val canRefresh = synchronized(runtime.hubStorageLock) {
                runtime.lifecycleGen == hubGen &&
                    (_state.value.workspaceMode as? WorkspaceMode.Live)?.connectionState != ConnectionState.Revoked &&
                    runtime.activeLiveConnection?.state?.value != ConnectionState.Revoked
            }
            if (canRefresh) {
                val testOverride = snapshotRefreshOverrideForTest
                if (testOverride != null) {
                    testOverride(hubGen, null)
                } else {
                    connectionCoordinator.requestLiveSnapshotRefresh(hubGen, null)
                }
            }
        },
        demoStringsProvider = {
            val ctx = runtime.appContext?.let { SpatialLocale.wrapContext(it, _state.value.selectedLanguageTag) }
            if (ctx == null) {
                SpatialMachineDemoStrings()
            } else {
                SpatialMachineDemoStrings(
                    outdatedHint = ctx.getString(persona.spacepro.R.string.spacepro_machine_mgmt_demo_outdated_hint),
                    usageToday = ctx.getString(persona.spacepro.R.string.spacepro_machine_mgmt_demo_usage_today),
                    windowFiveHour = ctx.getString(persona.spacepro.R.string.spacepro_machine_mgmt_demo_window_5h),
                    windowMonthlyBudget = ctx.getString(persona.spacepro.R.string.spacepro_machine_mgmt_demo_window_monthly),
                    windowWeeklyQuota = ctx.getString(persona.spacepro.R.string.spacepro_machine_mgmt_demo_window_weekly),
                    poolHealthyDetail = ctx.getString(persona.spacepro.R.string.spacepro_machine_mgmt_demo_pool_healthy),
                )
            }
        },
        isExternalMachineMutationActiveLocked = { machineId ->
            computerPairingCoordinator.isMachineOpActiveLocked(machineId)
        },
        pendingIncarnationForMachineLocked = { machineId ->
            computerPairingCoordinator.ensureAndGetPendingIncarnationLocked(machineId)
        },
        onMachineRemovedLocallyLocked = { machineId ->
            computerPairingCoordinator.onExternalMachineRemovedLocked(machineId)
        },
        isExternalNameReservedLocked = { destName ->
            computerPairingCoordinator.isNameReservedByPairingLocked(destName)
        },
        onExternalReservationsChangedLocked = {
            computerPairingCoordinator.publishExternalReservationsLocked()
        },
    )

    private val starredMessagesCoordinator = SpatialStarredMessagesCoordinator(
        hubStorageLock = runtime.hubStorageLock,
        state = _state,
        defaultScope = scope,
        currentGenLocked = { runtime.lifecycleGen },
        activeScopeLocked = { runtime.hubCoroutineScope },
        activeLiveConnectionLocked = { runtime.activeLiveConnection },
        activeDemoHubLocked = { runtime.activeDemoHub },
        isCurrentHubGen = runtime::isCurrentHubGen,
        onNavigateToVerifiedMessage = { snapshot, hubGen ->
            if (!runtime.isCurrentHubGen(hubGen)) return@SpatialStarredMessagesCoordinator
            val key = snapshot.source.sessionKey
            if (snapshot.conversation == persona.core.contracts.api.StarredConversation.Assistant) {
                val known = synchronized(runtime.hubStorageLock) {
                    if (runtime.lifecycleGen != hubGen) return@SpatialStarredMessagesCoordinator
                    _state.value.sessions.any { it.key == key }
                }
                if (known) {
                    selectPrimaryDestination(PrimaryDestination.Assistant, expectedHubGen = hubGen)
                    selectAssistantSession(key, expectedHubGen = hubGen)
                } else {
                    openAssistantSearchResult(
                        sessionKey = key,
                        title = snapshot.title.ifBlank { snapshot.speaker },
                        updatedAt = snapshot.writtenAt,
                        manager = snapshot.sourceManager,
                        expectedHubGen = hubGen,
                    )
                }
            } else {
                sessionStreamCoordinator.ensureAgentSessionStub(
                    sessionKey = key,
                    title = snapshot.title.ifBlank { snapshot.speaker },
                    updatedAt = snapshot.writtenAt,
                    expectedHubGen = hubGen,
                )
                sessionStreamCoordinator.openAgentInSubwindow(key, SubwindowTab.Chat, expectedHubGen = hubGen)
            }
        },
        onItemsMergedLocked = { key, items ->
            sessionStreamCoordinator.reconcileEchoedItemsLocked(key, items)
        },
    )

    internal var snapshotRefreshOverrideForTest: ((expectedHubGen: Long, onComplete: ((Boolean) -> Unit)?) -> Unit)? = null

    private val agentLifecycleCoordinator: SpatialAgentLifecycleCoordinator = SpatialAgentLifecycleCoordinator(
        hubStorageLock = runtime.hubStorageLock,
        state = _state,
        defaultScope = scope,
        currentGenLocked = { runtime.lifecycleGen },
        activeScopeLocked = { runtime.hubCoroutineScope },
        activeLiveConnectionLocked = { runtime.activeLiveConnection },
        activeDemoHubLocked = { runtime.activeDemoHub },
        activeHubScopeLocked = { runtime.activeHubScope },
        activeTokenLocked = { runtime.activeToken },
        activeHubUrlLocked = { runtime.activeHubUrl },
        isCurrentHubGen = runtime::isCurrentHubGen,
        onRequestSnapshotRefresh = { hubGen, onComplete ->
            val testOverride = snapshotRefreshOverrideForTest
            if (testOverride != null) {
                testOverride(hubGen, onComplete)
            } else {
                connectionCoordinator.requestLiveSnapshotRefresh(hubGen, onComplete)
            }
        },
        onOpenForkedSession = { hubGen, key ->
            sessionStreamCoordinator.openAgentInSubwindow(key, SubwindowTab.Chat, expectedHubGen = hubGen)
        },
        onSessionRemoved = { hubGen, key ->
            sessionStreamCoordinator.closeSubwindowIfInspecting(hubGen, key)
            swarmBoardCoordinator.reconcileVisibility()
        },
        onClearPreservedSessionStubLocked = { key -> runtime.searchOpenedSessions.remove(key) },
        isPreservedStubLocked = { key -> key in runtime.searchOpenedSessions },
        onRegisterDemoSyntheticSessionLocked = { key, items ->
            runtime.demoSyntheticItems[key] = items.toMutableList()
        },
        onUpdatePreservedSessionTitleLocked = { key, title ->
            runtime.searchOpenedSessions[key]?.let { existing ->
                runtime.searchOpenedSessions[key] = existing.copy(title = title)
            }
        },
        stubGenerationLocked = { key -> runtime.readOnlyStubGenerationLocked(key) },
        onPromotedStubRestored = { hubGen, key ->
            if (runtime.isCurrentHubGen(hubGen)) {
                terminalCoordinator.ensureTerminalPreview(
                    sessionKey = key,
                    expectedHubGen = hubGen,
                    requireMountedConsumer = true,
                )
            }
        },
    )

    private val agentModesCoordinator: SpatialAgentModesCoordinator = SpatialAgentModesCoordinator(
        hubStorageLock = runtime.hubStorageLock,
        state = _state,
        defaultScope = scope,
        currentGenLocked = { runtime.lifecycleGen },
        activeScopeLocked = { runtime.hubCoroutineScope },
        activeLiveConnectionLocked = { runtime.activeLiveConnection },
        activeDemoHubLocked = { runtime.activeDemoHub },
        activeHubScopeLocked = { runtime.activeHubScope },
        activeTokenLocked = { runtime.activeToken },
        activeHubUrlLocked = { runtime.activeHubUrl },
        isCurrentHubGen = runtime::isCurrentHubGen,
        onRequestSnapshotRefresh = { hubGen, onComplete ->
            val testOverride = snapshotRefreshOverrideForTest
            if (testOverride != null) {
                testOverride(hubGen, onComplete)
            } else {
                connectionCoordinator.requestLiveSnapshotRefresh(hubGen, onComplete)
            }
        },
        isPreservedStubLocked = { key -> key in runtime.searchOpenedSessions },
    )

    private val machineMetricsCoordinator: SpatialMachineMetricsCoordinator = SpatialMachineMetricsCoordinator(
        hubStorageLock = runtime.hubStorageLock,
        state = _state,
        defaultScope = scope,
        currentGenLocked = { runtime.lifecycleGen },
        activeScopeLocked = { runtime.hubCoroutineScope },
        activeLiveConnectionLocked = { runtime.activeLiveConnection },
        activeDemoHubLocked = { runtime.activeDemoHub },
        activeTokenLocked = { runtime.activeToken },
        activeHubUrlLocked = { runtime.activeHubUrl },
        isCurrentHubGen = runtime::isCurrentHubGen,
        isCurrentLiveConnection = runtime::isCurrentLiveConnection,
        onResetDashboardMetricsCacheLocked = { parityCoordinator.resetMetricsHttpCacheLocked() },
    )

    private val terminalPanesCoordinator: SpatialTerminalPanesCoordinator = SpatialTerminalPanesCoordinator(
        hubStorageLock = runtime.hubStorageLock,
        state = _state,
        defaultScope = scope,
        currentGenLocked = { runtime.lifecycleGen },
        activeScopeLocked = { runtime.hubCoroutineScope },
        activeLiveConnectionLocked = { runtime.activeLiveConnection },
        activeDemoHubLocked = { runtime.activeDemoHub },
        isCurrentHubGen = runtime::isCurrentHubGen,
        advanceNavTokenLocked = { sessionStreamCoordinator.advanceTerminalNavigationTokenLocked() },
        onOpenAgentTerminal = { hubGen, key, expectedNavToken ->
            sessionStreamCoordinator.openAgentInSubwindow(
                sessionKey = key,
                tab = SubwindowTab.Terminal,
                expectedHubGen = hubGen,
                returnWebDestination = HubWebDestination.Machines,
                expectedNavigationToken = expectedNavToken,
            )
        },
        onOpenAgentTerminalIfValid = { hubGen, key, expectedNavToken, canProceedLocked ->
            sessionStreamCoordinator.openAgentInSubwindow(
                sessionKey = key,
                tab = SubwindowTab.Terminal,
                expectedHubGen = hubGen,
                returnWebDestination = HubWebDestination.Machines,
                expectedNavigationToken = expectedNavToken,
                canProceedLocked = canProceedLocked,
            )
        },
        onOpenStandaloneTerminal = { hubGen, paneKey, title, hostKind, workspaceId, tabId, paneId, isHomeSpace, onlyIfStillOnMachinesOrTerminal, expectedNavigationToken ->
            sessionStreamCoordinator.openStandaloneTerminalPane(
                paneKey = paneKey,
                title = title,
                hostKind = hostKind,
                workspaceId = workspaceId,
                tabId = tabId,
                paneId = paneId,
                isHomeSpace = isHomeSpace,
                expectedHubGen = hubGen,
                onlyIfStillOnMachinesOrTerminal = onlyIfStillOnMachinesOrTerminal,
                expectedNavigationToken = expectedNavigationToken,
            )
        },
        onOpenStandaloneTerminalIfValid = { hubGen, paneKey, title, hostKind, workspaceId, tabId, paneId, isHomeSpace, onlyIfStillOnMachinesOrTerminal, expectedNavigationToken, canProceedLocked ->
            sessionStreamCoordinator.openStandaloneTerminalPane(
                paneKey = paneKey,
                title = title,
                hostKind = hostKind,
                workspaceId = workspaceId,
                tabId = tabId,
                paneId = paneId,
                isHomeSpace = isHomeSpace,
                expectedHubGen = hubGen,
                onlyIfStillOnMachinesOrTerminal = onlyIfStillOnMachinesOrTerminal,
                expectedNavigationToken = expectedNavigationToken,
                canProceedLocked = canProceedLocked,
            )
        },
        onCloseStandaloneTerminals = { hubGen, paneKeys ->
            sessionStreamCoordinator.closeStandaloneTerminalsIfInspecting(hubGen, paneKeys)
        },
        onEnsureLaunchersLoaded = { machineId, hubGen, forceRefresh ->
            agentModesCoordinator.ensureLaunchersForMachine(machineId, expectedHubGen = hubGen, forceRefresh = forceRefresh)
        },
        onEnsureHostLaunchersLoaded = { machineId, host, hubGen, forceRefresh ->
            agentModesCoordinator.ensureLaunchersForMachine(
                machineId,
                expectedHubGen = hubGen,
                forceRefresh = forceRefresh,
                host = host,
            )
        },
        verifyLiveGitBranch = { hubGen, machineId, cwd ->
            val conn = synchronized(runtime.hubStorageLock) {
                if (runtime.isCurrentHubGen(hubGen)) runtime.activeLiveConnection else null
            } ?: return@SpatialTerminalPanesCoordinator null
            persona.core.hub.HubSessionFiles(conn).status(machineId, cwd).branch
        },
    )

    private val swarmBoardCoordinator: SpatialSwarmBoardCoordinator = SpatialSwarmBoardCoordinator(
        hubStorageLock = runtime.hubStorageLock,
        state = _state,
        defaultScope = scope,
        currentGenLocked = { runtime.lifecycleGen },
        activeScopeLocked = { runtime.hubCoroutineScope },
        activeLiveConnectionLocked = { runtime.activeLiveConnection },
        activeDemoHubLocked = { runtime.activeDemoHub },
        isCurrentHubGen = runtime::isCurrentHubGen,
        attachedDetachedWindowKeysLocked = { sessionStreamCoordinator.saveableDetachedWindowKeysLocked() },
        onOpenWorkerSession = { hubGen, workerKey, title ->
            sessionStreamCoordinator.openAgentWorkerSession(
                sessionKey = workerKey,
                title = title,
                tab = SubwindowTab.Chat,
                expectedHubGen = hubGen,
            )
        },
    )

    private val serverSettingsCoordinator = SpatialServerSettingsCoordinator(
        hubStorageLock = runtime.hubStorageLock,
        state = _state,
        defaultScope = scope,
        currentGenLocked = { runtime.lifecycleGen },
        isCurrentHubGen = runtime::isCurrentHubGen,
        activeLiveConnectionLocked = { runtime.activeLiveConnection },
        activeTokenLocked = { runtime.activeToken },
        activeDeviceIdLocked = { runtime.activeDeviceId },
        activeScopeLocked = { runtime.hubCoroutineScope },
    )

    private val dictationCoordinator: SpatialDictationCoordinator = SpatialDictationCoordinator(
        scope = scope,
        state = _state,
        getAppContext = { runtime.appContext },
        setAppContext = { runtime.appContext = it },
        hubDictationConfigProvider = {
            runtime.currentHubDictationConfig { _state.value.dictationSettings.shouldUseHub }
        },
        currentHubGen = { synchronized(runtime.hubStorageLock) { runtime.lifecycleGen } },
        runIfCurrentHubGen = { expectedHubGen, block ->
            synchronized(runtime.hubStorageLock) {
                if (runtime.lifecycleGen != expectedHubGen) {
                    false
                } else {
                    block()
                    true
                }
            }
        },
        onSendMessage = { key, text, expectedHubGen, allowedPhotoIds ->
            messageSendCoordinator.sendMessage(key, text, expectedHubGen, allowedPhotoIds)
        },
        onDispatchVoicePrompt = { prompt, expectedHubGen -> dispatchVoicePrompt(prompt, expectedHubGen) },
        onInterruptSession = ::interruptSession,
        onDictationReleasedLocked = { key -> messageSendCoordinator.flushDeferredRestoresLocked(key) },
        onComposerDraftMutatedLocked = { key, draft -> messageSendCoordinator.onComposerEditedLocked(key, draft) },
    )

    /** High-frequency (~30 Hz) microphone meter stream isolated from [state] to avoid full-tree recompositions. */
    val voiceMeter: StateFlow<VoiceMeterFrame> get() = dictationCoordinator.voiceMeter

    private val photoCoordinator: SpatialPhotoCoordinator = SpatialPhotoCoordinator(
        state = _state,
        defaultScope = scope,
        activeScopeProvider = { runtime.hubCoroutineScope },
        activeHubScopeProvider = { runtime.activeHubScope },
        activeComposerProvider = { runtime.activeComposerService },
        activeImageLimitsProvider = { runtime.activeImageLimits() },
        hubStorageLock = runtime.hubStorageLock,
        currentGenLocked = { runtime.lifecycleGen },
        deferredRestorePhotosProvider = { messageSendCoordinator.deferredRestorePhotosSnapshot() },
        onPendingPhotosRemovedLocked = { key -> messageSendCoordinator.flushDeferredRestoresLocked(key) },
        onComposerPhotosMutatedLocked = { key -> messageSendCoordinator.onComposerEditedLocked(key) },
        onComposerGenerationBumpedLocked = { key -> messageSendCoordinator.bumpComposerGenerationLocked(key) },
    )

    /** Turns a capture into the JPEG that goes up; replaced in tests, which cannot decode images. */
    internal var photoStager: suspend (File, ImageLimits) -> File
        get() = photoCoordinator.photoStager
        set(value) { photoCoordinator.photoStager = value }

    /** Exposes localized photo-only stand-in text for language-switch retry tests. */
    internal var photoOnlyWordsForTest: String
        get() = photoCoordinator.photoOnlyWords
        set(value) { photoCoordinator.photoOnlyWords = value }

    private val approvalCoordinator = SpatialApprovalAndReviewCoordinator(
        hubStorageLock = runtime.hubStorageLock,
        state = _state,
        defaultScope = scope,
        currentGenLocked = { runtime.lifecycleGen },
        activeScopeLocked = { runtime.hubCoroutineScope },
        activeHubScopeLocked = { runtime.activeHubScope },
        activeChatTransportLocked = { runtime.activeChatTransport },
        activeReviewApiLocked = { runtime.reviewApiOverride ?: runtime.activeReviewApi },
        onFormUpdatedLocked = { updated -> runtime.recordInteractionMutationLocked(updated.id, updated) },
        onInteractionResolved = { interactionId, fallbackKey, hubGen, hubScope, transport, activeScope ->
            sessionStreamCoordinator.updatePendingInteraction(
                interactionId = interactionId,
                fallbackSessionKey = fallbackKey,
                expectedHubGen = hubGen,
                expectedHubScope = hubScope,
                chatTransport = transport,
                childScope = activeScope,
                reloadResolvedSession = true,
            )
        },
        stubGenerationLocked = { key -> runtime.readOnlyStubGenerationLocked(key) },
    )

    internal var hasLiveConnectionOverrideForTest: (() -> Boolean)? = null
    internal var socketGenOverrideForTest: (() -> Long?)? = null
    internal var barrierPingOverrideForTest: ((String) -> Boolean)? = null

    private val terminalCoordinator = SpatialTerminalCoordinator(
        hubStorageLock = runtime.hubStorageLock,
        terminalGridsLock = runtime.terminalGridsLock,
        state = _state,
        defaultScope = scope,
        currentGenLocked = { runtime.lifecycleGen },
        activeScopeLocked = { runtime.hubCoroutineScope },
        activeHubScopeLocked = { runtime.activeHubScope },
        activeTerminalTransportLocked = { runtime.activeTerminalTransport },
        hasLiveConnectionLocked = { hasLiveConnectionOverrideForTest?.invoke() ?: (runtime.activeLiveConnection != null) },
        activeHelloLocked = { runtime.activeLiveConnection?.currentHello?.value },
        activeSocketGenLocked = { socketGenOverrideForTest?.invoke() ?: runtime.activeLiveConnection?.currentHello?.value?.generation },
        sendBarrierPingLocked = { barrierId ->
            barrierPingOverrideForTest?.invoke(barrierId) ?: (
                runtime.activeLiveConnection?.send(
                    kotlinx.serialization.json.buildJsonObject {
                        put("type", kotlinx.serialization.json.JsonPrimitive("ping"))
                        put("id", kotlinx.serialization.json.JsonPrimitive(barrierId))
                    },
                ) == true
                )
        },
        isTerminalInUseLocked = { ui, key -> sessionStreamCoordinator.isTerminalInUseLocked(ui, key) },
        isTerminalTrackedLocked = { key -> sessionStreamCoordinator.isTerminalTrackedLocked(key) },
        markTerminalTrackedLocked = { key -> sessionStreamCoordinator.markTerminalTrackedLocked(key) },
        subscribeTerminalIfStillTracked = { hubGen, transport, sessionKey ->
            sessionStreamCoordinator.subscribeTerminalIfStillTracked(
                hubGen = hubGen,
                connection = null,
                terminalTransport = transport,
                sessionKey = sessionKey,
            )
        },
        stubGenerationLocked = { key -> runtime.readOnlyStubGenerationLocked(key) },
        onTerminalSnapshotPublished = { key, snapshot ->
            terminalPanesCoordinator.onTerminalSnapshotPublished(key, snapshot)
        },
    )

    private val sessionStreamCoordinator: SpatialSessionStreamCoordinator = SpatialSessionStreamCoordinator(
        runtime = runtime,
        state = _state,
        defaultScope = scope,
        onSubscribeTerminalAtCurrentSize = { transport, key, isReconnect ->
            terminalCoordinator.subscribeAtCurrentSize(
                transport = transport,
                sessionKey = key,
                takeover = false,
                isReconnect = isReconnect,
                skipIfAlreadySubscribedOnCurrentSocket = true,
            )
        },
        onApplyTerminalEvent = { event, expectedHubGen -> terminalCoordinator.applyTerminalEvent(event, expectedHubGen) },
        onApplyTerminalControlEvent = { event, expectedHubGen -> terminalCoordinator.applyTerminalControlEvent(event, expectedHubGen) },
        onEventStreamHello = { hello, expectedHubGen -> terminalCoordinator.onEventStreamHello(hello, expectedHubGen) },
        onEventStreamHelloDeliveredLocked = { hello, hubGen, liveConn ->
            val helloGen = liveConn?.currentHello?.value?.takeIf { it.hello === hello }?.generation
            machineManagementCoordinator.onEventStreamHelloDeliveredLocked(hubGen, liveConn, helloGen)
        },
        onValidatedEventStreamSocketGenLocked = { hubGen, liveConn ->
            machineManagementCoordinator.currentEventStreamHelloSocketGenLocked(hubGen, liveConn)
        },
        onEventStreamPong = { pongId, expectedHubGen -> terminalCoordinator.onEventStreamPong(pongId, expectedHubGen) },
        onRecordTerminalUnsubscribeBarrier = { key, expectedHubGen -> terminalCoordinator.recordUnsubscribeBarrier(key, expectedHubGen) },
        onClearTerminalControlLocked = { key -> terminalCoordinator.clearTerminalControlLocked(key) },
        onEnsureTerminalPreview = { key, expectedHubGen, requireMountedConsumer ->
            terminalCoordinator.ensureTerminalPreview(
                sessionKey = key,
                expectedHubGen = expectedHubGen,
                requireMountedConsumer = requireMountedConsumer,
            )
        },
        onRefreshSessionFiles = { key -> knowledgeAndFilesCoordinator.refreshSessionFiles(key) },
        onRefreshSessionReview = { key -> approvalCoordinator.refreshSessionReview(key) },
        onRefreshLiveSnapshot = { hubGen, connection, hubScope, childScope, chatTransport, messageTransport, terminalTransport, inboxTransport ->
            connectionCoordinator.refreshLiveSnapshot(
                hubGen = hubGen,
                connection = connection,
                hubScope = hubScope,
                childScope = childScope,
                chatTransport = chatTransport,
                messageTransport = messageTransport,
                terminalTransport = terminalTransport,
                inboxTransport = inboxTransport,
            )
        },
        onRefreshHubParity = { hubGen, connection, childScope ->
            parityCoordinator.refreshHubParityFor(hubGen, connection, childScope)
        },
        onActiveAssistantChanged = {
            savedPromptsCoordinator.onActiveAssistantChanged()
            starredMessagesCoordinator.onActiveAssistantChanged()
            swarmBoardCoordinator.reconcileVisibility()
        },
        onSavedPromptsEvent = { manager, hubGen -> savedPromptsCoordinator.onSavedPromptsEvent(manager, hubGen) },
        onStarredMessagesEvent = { manager, hubGen -> starredMessagesCoordinator.onStarredMessagesEvent(manager, hubGen) },
        onHubUpdateEvent = { update, redacted, hubGen -> serverSettingsCoordinator.onHubUpdateEvent(update, redacted, hubGen) },
        onManagersEvent = { hubGen ->
            synchronized(runtime.hubStorageLock) {
                if (runtime.lifecycleGen == hubGen) {
                    parityCoordinator.invalidateExtensionsAuthorityLocked()
                    computerPairingCoordinator.onManagersChangedLocked(expectedHubGen = hubGen)
                }
            }
            assistantGovernanceCoordinator.onManagersRosterInvalidated(hubGen)
            assistantModelsCoordinator.onManagersRosterInvalidated(hubGen)
            extensionMarketsCoordinator.onManagersRosterInvalidated(hubGen)
            extensionsCoordinator.onManagersRosterInvalidated(hubGen)
            // R34-P2-2: Recover live installed-extension authority automatically after any ManagersEvent!
            parityCoordinator.refreshHubParity(coalesceIfActive = true)
        },
        onExtensionOperationEvent = { event, hubGen ->
            // R36-P2-5 / R36-P2-6 / R42-P2-6 / R47-P2-10 / R60-P2-10: Reconcile Market operation card FIRST so
            // Market and Governance share the exact same uninstall-supersession decision before creating tombstones
            // or advancing parity mutation ordering!
            val marketDecision = extensionMarketsCoordinator.onExtensionOperationEvent(
                operation = event.operation,
                manager = event.manager,
                expectedHubGen = hubGen,
            )
            if (event.operation.state == persona.core.contracts.api.ExtensionOperation.Succeeded &&
                !marketDecision.uninstallEvictionSuperseded
            ) {
                synchronized(runtime.hubStorageLock) {
                    if (runtime.lifecycleGen == hubGen) {
                        parityCoordinator.recordExtensionRowMutationLocked()
                    }
                }
            }
            val shouldRefreshGovernance = assistantGovernanceCoordinator.onExtensionOperationEvent(
                operation = event.operation,
                manager = event.manager,
                expectedHubGen = hubGen,
                uninstallSuperseded = marketDecision.uninstallEvictionSuperseded,
            )
            if (!marketDecision.uninstallEvictionSuperseded) {
                parityCoordinator.refreshHubParity(coalesceIfActive = true)
            }
            if (shouldRefreshGovernance) {
                assistantGovernanceCoordinator.refreshForExtensionOperation(expectedHubGen = hubGen)
            }
        },
        onPrepareMachinesManagementReconcileLocked = { hubGen, current, machines, eventSocketGen, prebuiltMachineIndex ->
            // P1-06, P2-R5-01, P2-08(R22), P2-01(R33) & P2-01(R36): Sync incoming pending incarnation
            // tokens BEFORE management checks removal/rename consent, while still preparing management
            // BEFORE final pairing reconciliation so the atomic commit captures updated reservations!
            computerPairingCoordinator.syncPendingIncarnationsForMachinesLocked(machines, prebuiltMachineIndex)
            val mgmtDelta = machineManagementCoordinator.prepareMachinesReconcileLocked(
                expectedHubGen = hubGen,
                curState = current,
                machines = machines,
                sourceSocketGen = null,
                isFromEventStream = true,
                prebuiltIndex = prebuiltMachineIndex,
            )
            val pairingApply = computerPairingCoordinator.prepareMachinesReconcileLocked(
                machines = machines,
                sourceSocketGen = eventSocketGen,
                prebuiltIndex = prebuiltMachineIndex,
            )
            val portApply = portPreviewCoordinator.prepareMachinesReconcileLocked(
                machines = machines,
                prebuiltIndex = prebuiltMachineIndex,
            )
            val telemetryDelta = machineMetricsCoordinator.prepareMachinesReconcileLocked(
                expectedHubGen = hubGen,
                current = current,
                machines = machines,
                prebuiltIndex = prebuiltMachineIndex,
            )
            val apply: (SpatialUiState) -> SpatialUiState = { st ->
                val withMgmt = machineManagementCoordinator.applyMachinesReconcileDelta(st, mgmtDelta)
                val withTelemetry = machineMetricsCoordinator.applyMachinesReconcileDelta(withMgmt, telemetryDelta)
                portApply(pairingApply(withTelemetry))
            }
            apply
        },
        onReconcileSessionsLocked = { incoming, complete, machineId ->
            agentModesCoordinator.reconcileSessionsLocked(incoming, complete, machineId)
            agentLifecycleCoordinator.reconcileSessionsLocked(incoming, complete, machineId)
        },
        onReconcileModelsAfterSessionsMergedLocked = { incoming, removedFromLifecycle ->
            val hubGen = runtime.lifecycleGen
            val coveredWsKeys = HashSet<SessionKey>(incoming.size + removedFromLifecycle.size)
            incoming.forEach { coveredWsKeys += it.key }
            coveredWsKeys.addAll(removedFromLifecycle)
            // R53-P2-15 / R54-P2-8 / R54-P2-9: Evaluate runtime clear-guard TTL against WS session rows AFTER
            // merging incoming rows into `state.sessions`, preserving live preliminary clear guards within TTL via
            // `clearRetiredBeforeImagePicksForWsConvergenceLocked` so lagging HTTP snapshots cannot revert WS nulls!
            val hasObservedDefault = assistantDefaultManagerDiscovery.hasObservedLocked(hubGen)
            val observedDefaultMgr = if (hasObservedDefault) assistantDefaultManagerDiscovery.observedManagerLocked(hubGen) else null
            val defaultInvalidated = !hasObservedDefault || assistantDefaultManagerDiscovery.isOwnershipInvalidatedLocked(hubGen)
            val retainedWsClearGuardKeys = HashSet<SessionKey>()
            val expiredWsClearGuardKeys = runtime.evaluateWsClearGuardsLocked(
                incoming = incoming,
                observedDefaultManager = observedDefaultMgr,
                defaultOwnershipInvalidated = defaultInvalidated,
                retainedClearGuardKeysOut = retainedWsClearGuardKeys,
            )
            if (retainedWsClearGuardKeys.isNotEmpty()) {
                connectionCoordinator.scheduleBeforeImageRecheckIfNeededLocked(hubGen)
            }
            assistantModelsCoordinator.onAuthoritativeSessionsSnapshotCommittedLocked(
                hubGen = hubGen,
                sessions = incoming,
                coveredKeys = coveredWsKeys,
                isStaleRetiredPreClearPick = runtime::isPickStaleAgainstClearLocked,
                onClearConvergedLocked = runtime::clearRetiredBeforeImagePicksForWsConvergenceLocked,
                expiredClearGuardKeys = expiredWsClearGuardKeys,
            )
        },
        onVisibilityChanged = { swarmBoardCoordinator.reconcileVisibility() },
        onLiveSessionActivity = { hubGen -> swarmBoardCoordinator.reprobeVisibleSessions(hubGen, force = false) },
        onInvalidateReadOnlyStubLocked = { key -> terminalCoordinator.invalidateReadOnlyStubLocked(key) },
        onStopInlineDictationForSession = { key, hubGen ->
            dictationCoordinator.stopInlineDictation(
                sendNow = false,
                expectedSessionKey = key,
                expectedHubGen = hubGen,
            )
        },
        onMessageDeliveredOrKeptLocked = { key, clientMsgId ->
            messageSendCoordinator.onMessageDeliveredOrKeptLocked(key, clientMsgId)
        },
        currentLayoutVersionLocked = { runtime.presetLayoutVersion },
    )

    internal val companionWindowsCoordinator: SpatialCompanionWindowsCoordinator = SpatialCompanionWindowsCoordinator(
        runtime = runtime,
        state = _state,
        sessionStreamCoordinator = sessionStreamCoordinator,
        onReconcileMachinesPeriodicRefreshLocked = { workspaceCoordinator.reconcileMachinesPeriodicRefreshLocked() },
    )

    internal val workspaceCoordinator: SpatialWorkspaceCoordinator = SpatialWorkspaceCoordinator(
        runtime = runtime,
        state = _state,
        defaultScope = scope,
        sessionStreamCoordinator = sessionStreamCoordinator,
        companionWindows = companionWindowsCoordinator,
        onCloseSubwindow = { expectedHubGen, restoreReturnDestination ->
            closeSubwindow(expectedHubGen = expectedHubGen, restoreReturnDestination = restoreReturnDestination)
        },
        onSelectAssistantSession = { sessionKey, expectedHubGen ->
            selectAssistantSession(sessionKey, expectedHubGen = expectedHubGen)
        },
        onPopOutAgentWindow = { context, sessionKey, expectedHubGen, expectedLayoutVersion ->
            popOutAgentWindow(
                context = context,
                sessionKey = sessionKey,
                expectedHubGen = expectedHubGen,
                expectedLayoutVersion = expectedLayoutVersion,
            )
        },
        onRefreshHubParityAutomatic = { refreshHubParity(automatic = true) },
        onReconcileSwarmVisibility = { swarmBoardCoordinator.reconcileVisibility() },
        onReconcileComputerPairingVisibilityLocked = { computerPairingCoordinator.reconcilePollingVisibilityLocked() },
    )

    private val messageSendCoordinator: SpatialMessageSendCoordinator = SpatialMessageSendCoordinator(
        runtime = runtime,
        state = _state,
        defaultScope = scope,
        photoCoordinator = photoCoordinator,
        onLoadSessionItemsFor = { key, hubGen, transport, hubScope, activeScope ->
            sessionStreamCoordinator.loadSessionItemsFor(
                sessionKey = key,
                hubGen = hubGen,
                transport = transport,
                hubScope = hubScope,
                activeScope = activeScope,
            )
        },
        onOpenAgentInSubwindow = { key, tab, expectedHubGen ->
            openAgentInSubwindow(key, tab, expectedHubGen = expectedHubGen)
        },
        onSendTerminalKeys = { key, keys, text, expectedHubGen -> val _ = sendTerminalKeys(key, keys, text, expectedHubGen) },
        onNavigateToAssistantForVoice = { gen -> sessionStreamCoordinator.navigateToAssistantForVoice(gen) },
        onRestoredDraftClearedLocked = { key, clearedWords ->
            dictationCoordinator.onRestoredDraftClearedByReceiptLocked(key, clearedWords)
        },
    )

    private val connectionCoordinator: SpatialConnectionCoordinator = SpatialConnectionCoordinator(
        runtime = runtime,
        state = _state,
        defaultScope = scope,
        sshTunnel = sshTunnel,
        photoCoordinator = photoCoordinator,
        approvalCoordinator = approvalCoordinator,
        terminalCoordinator = terminalCoordinator,
        parityCoordinator = parityCoordinator,
        knowledgeAndFilesCoordinator = knowledgeAndFilesCoordinator,
        knowledgeCoordinator = knowledgeCoordinator,
        extensionsCoordinator = extensionsCoordinator,
        extensionMarketsCoordinator = extensionMarketsCoordinator,
        todosCoordinator = todosCoordinator,
        inboxCoordinator = inboxCoordinator,
        sessionGitWriteCoordinator = sessionGitWriteCoordinator,
        transcriptMutationsCoordinator = transcriptMutationsCoordinator,
        assistantThreadsCoordinator = assistantThreadsCoordinator,
        assistantMemoryCoordinator = assistantMemoryCoordinator,
        assistantRoutinesCoordinator = assistantRoutinesCoordinator,
        assistantModelsCoordinator = assistantModelsCoordinator,
        assistantGovernanceCoordinator = assistantGovernanceCoordinator,
        defaultManagerDiscovery = assistantDefaultManagerDiscovery,
        savedPromptsCoordinator = savedPromptsCoordinator,
        starredMessagesCoordinator = starredMessagesCoordinator,
        agentLifecycleCoordinator = agentLifecycleCoordinator,
        agentModesCoordinator = agentModesCoordinator,
        terminalPanesCoordinator = terminalPanesCoordinator,
        worktreesCoordinator = worktreesCoordinator,
        swarmBoardCoordinator = swarmBoardCoordinator,
        machineMetricsCoordinator = machineMetricsCoordinator,
        machineManagementCoordinator = machineManagementCoordinator,
        computerPairingCoordinator = computerPairingCoordinator,
        portPreviewCoordinator = portPreviewCoordinator,
        serverSettingsCoordinator = serverSettingsCoordinator,
        messageSendCoordinator = messageSendCoordinator,
        sessionStreamCoordinator = sessionStreamCoordinator,
        onPrepareCancelVoiceLocked = dictationCoordinator::prepareCancelVoiceLocked,
        onFinalizeCancelVoice = dictationCoordinator::finalizeCancelVoice,
        onEnsureTerminalPreview = { key, expectedHubGen, requireMountedConsumer ->
            terminalCoordinator.ensureTerminalPreview(
                sessionKey = key,
                expectedHubGen = expectedHubGen,
                requireMountedConsumer = requireMountedConsumer,
            )
        },
        onRefreshSessionReview = ::refreshSessionReview,
    )

    // ---- Bootstrap & Cockpit Navigation ----

    fun bootstrap(context: Context) {
        val app = context.applicationContext
        runtime.appContext = app
        val savedLang = SpatialLocale.loadSavedSelection(app)
        val savedAppearance = SpatialAppearance.fromPrefKey(SpatialLocale.loadAppearanceKey(app))
        val savedTypographyScale = SpatialTypographyScale.fromPrefKey(SpatialLocale.loadTypographyScaleKey(app))
        val savedCollapsed = SpatialLocale.loadSidebarCollapsed(app)
        val savedWorkspace = SpatialWorkspacePrefs.load(app)
        _state.update {
            it.copy(
                selectedLanguageTag = savedLang,
                spatialAppearance = savedAppearance,
                spatialTypographyScale = savedTypographyScale,
                sidebarCollapsed = savedCollapsed,
                savedWorkspace = savedWorkspace,
            )
        }
        val captures = File(app.cacheDir, PhotoCaptureActivity.CAPTURE_DIRECTORY)
        scope.launch(Dispatchers.IO) { sweepPhotoCaptures(captures) }
        sshTunnel.attach(SpaceProTunnelStore(app))
        connectionCoordinator.restoreSavedHubIfPresentAsync(app, allowWhileSettingsOpen = false) {
            probeLocalMacHub()
        }
    }

    fun selectPrimaryDestination(destination: PrimaryDestination, expectedHubGen: Long? = null) {
        val capturedHubGen: Long
        val hadSubwindow: Boolean
        synchronized(runtime.hubStorageLock) {
            if (expectedHubGen != null && runtime.lifecycleGen != expectedHubGen) return
            capturedHubGen = runtime.lifecycleGen
            sessionStreamCoordinator.advanceTerminalNavigationTokenLocked()
            hadSubwindow = _state.value.subwindowMode is SubwindowMode.AgentInspector ||
                _state.value.subwindowMode is SubwindowMode.TerminalPane
            _state.update {
                it.copy(
                    primaryDestination = destination,
                    overviewLink = null,
                    activeCustomDeskPresetId = if (destination != it.primaryDestination) null else it.activeCustomDeskPresetId,
                    settingsOpen = false,
                    activeWebDestination = null,
                    forceWebParity = false,
                )
            }
            workspaceCoordinator.reconcileMachinesPeriodicRefreshLocked()
        }
        if (hadSubwindow && runtime.isCurrentHubGen(capturedHubGen)) {
            closeSubwindow(expectedHubGen = capturedHubGen, restoreReturnDestination = false)
        }
        if (runtime.isCurrentHubGen(capturedHubGen)) {
            serverSettingsCoordinator.stopActiveUpdateCheck(expectedHubGen = capturedHubGen)
            swarmBoardCoordinator.reconcileVisibility()
            connectionCoordinator.resumeDeferredStartupRestoreIfIdle()
        }
    }

    fun openHubWebDestination(
        destination: HubWebDestination?,
        forceWeb: Boolean = false,
        expectedHubGen: Long? = null,
        overviewLink: SpatialOverviewLink? = null,
    ) {
        val capturedHubGen: Long
        val dismissInspector: Boolean
        synchronized(runtime.hubStorageLock) {
            if (expectedHubGen != null && runtime.lifecycleGen != expectedHubGen) return
            capturedHubGen = runtime.lifecycleGen
            val current = _state.value
            if (overviewLink != null && !overviewLink.accepts(current, destination, capturedHubGen)) return
            sessionStreamCoordinator.advanceTerminalNavigationTokenLocked()
            dismissInspector = current.subwindowMode is SubwindowMode.TerminalPane ||
                (destination == HubWebDestination.Overview && current.subwindowMode is SubwindowMode.AgentInspector)
            _state.update {
                it.copy(
                    primaryDestination = when {
                        overviewLink != null -> PrimaryDestination.Assistant
                        destination == HubWebDestination.Overview -> it.currentOverviewLink?.origin ?: it.primaryDestination
                        else -> it.primaryDestination
                    },
                    overviewLink = overviewLink ?: it.currentOverviewLink?.takeIf { link ->
                        link.destination == destination && link.hubGeneration == capturedHubGen &&
                            it.forceWebParity != forceWeb && !it.workspaceMode.requiresPairingForReview
                    },
                    activeWebDestination = destination,
                    forceWebParity = forceWeb,
                    settingsOpen = false,
                )
            }
        }
        if (dismissInspector && runtime.isCurrentHubGen(capturedHubGen)) {
            closeSubwindow(expectedHubGen = capturedHubGen, restoreReturnDestination = false)
        }
        if (!runtime.isCurrentHubGen(capturedHubGen)) return
        synchronized(runtime.hubStorageLock) {
            if (runtime.lifecycleGen == capturedHubGen) {
                workspaceCoordinator.reconcileMachinesPeriodicRefreshLocked()
            }
        }
        serverSettingsCoordinator.stopActiveUpdateCheck()
        swarmBoardCoordinator.reconcileVisibility()
        connectionCoordinator.resumeDeferredStartupRestoreIfIdle()
        if (destination != null && !forceWeb && destination in NativeSpatialWorkbenchDestinations) {
            if (destination == HubWebDestination.Knowledge) {
                if (overviewLink != null) {
                    assistantMemoryCoordinator.selectSection(SpatialKnowledgeSection.KnowledgeBase, expectedHubGen = capturedHubGen)
                }
                knowledgeCoordinator.refreshKnowledge(expectedHubGen = capturedHubGen)
                if (_state.value.assistantMemory.activeSection != SpatialKnowledgeSection.KnowledgeBase) {
                    assistantMemoryCoordinator.refresh(expectedHubGen = capturedHubGen)
                }
            } else {
                refreshHubParity(expectedHubGen = capturedHubGen)
                if (destination == HubWebDestination.Extensions) {
                    extensionsCoordinator.refreshGlobalAutoUpgrades(expectedHubGen = capturedHubGen)
                }
            }
        }
    }

    internal fun closeWorkbench(expectedHubGen: Long? = null) {
        val destination = if (_state.value.currentOverviewLink != null) HubWebDestination.Overview else null
        openHubWebDestination(destination, expectedHubGen = expectedHubGen)
    }

    internal fun openOverviewRequest(request: Interaction, expectedHubGen: Long) {
        sessionStreamCoordinator.reviewNextNeedsYou(request = request, expectedHubGen = expectedHubGen)
    }

    internal fun openOverviewAgent(key: SessionKey, expectedHubGen: Long) {
        sessionStreamCoordinator.openAgentInSubwindow(
            key, SubwindowTab.Chat, expectedHubGen = expectedHubGen,
            returnWebDestination = HubWebDestination.Overview,
            canProceedLocked = { _state.value.canOpenOverviewAgent(key) },
        )
    }

    /** Only explicit refresh retries the live roster, sessions and questions. A successful snapshot refreshes parity. */
    internal suspend fun refreshOverview(expectedHubGen: Long): Boolean {
        val live = synchronized(runtime.hubStorageLock) {
            val current = _state.value
            if (expectedHubGen != runtime.lifecycleGen || !current.showingOverview) return false
            when (val mode = current.workspaceMode) {
                WorkspaceMode.Demo -> false
                WorkspaceMode.Unpaired -> return false
                is WorkspaceMode.Live -> if (mode.connectionState == ConnectionState.Online) true else return false
            }
        }
        refreshKnowledge(expectedHubGen = expectedHubGen)
        if (!live) {
            refreshHubParity(automatic = true, expectedHubGen = expectedHubGen)
            return true
        }
        val result = CompletableDeferred<Boolean>()
        val refresh = snapshotRefreshOverrideForTest ?: connectionCoordinator::requestLiveSnapshotRefresh
        refresh(expectedHubGen) { result.complete(it) }
        val success = result.await()
        if (!success) refreshHubParity(automatic = true, expectedHubGen = expectedHubGen)
        return success
    }

    // ---- Knowledge, Files, and Hub Parity Workbenches ----

    fun selectKnowledgeKind(kind: KnowledgeKind, expectedHubGen: Long? = null) =
        knowledgeCoordinator.selectKnowledgeKind(kind, expectedHubGen)
    fun selectKnowledgeTag(tag: String?, expectedHubGen: Long? = null) =
        knowledgeCoordinator.selectKnowledgeTag(tag, expectedHubGen)
    fun refreshKnowledge(expectedHubGen: Long? = null) =
        knowledgeCoordinator.refreshKnowledge(expectedHubGen = expectedHubGen)
    fun updateKnowledgeSearch(query: String, expectedHubGen: Long? = null) =
        knowledgeCoordinator.updateKnowledgeSearch(query, expectedHubGen)
    fun openKnowledgeEntry(kind: KnowledgeKind, id: String, query: String? = null, expectedHubGen: Long? = null) =
        knowledgeCoordinator.openKnowledgeEntry(kind, id, query, expectedHubGen)
    fun closeKnowledgeEntry(expectedHubGen: Long? = null) =
        knowledgeCoordinator.closeKnowledgeEntry(expectedHubGen)
    fun dismissKnowledgeFeedback(expectedHubGen: Long? = null) =
        knowledgeCoordinator.dismissFeedback(expectedHubGen)
    fun dismissKnowledgeLessonConflictDraft(expectedHubGen: Long? = null) =
        knowledgeCoordinator.dismissLessonConflictDraft(expectedHubGen)
    fun saveKnowledgeEntryMetadata(
        kind: KnowledgeKind,
        id: String,
        draft: SpatialKnowledgeEditDraft,
        expectedHubGen: Long? = null,
    ) = knowledgeCoordinator.saveEntryMetadata(kind, id, draft, expectedHubGen)
    fun mutateProjectMilestone(
        projectId: String,
        edit: persona.core.contracts.api.KnowledgeMilestoneEdit,
        expectedHubGen: Long? = null,
    ) = knowledgeCoordinator.mutateProjectMilestone(projectId, edit, expectedHubGen)
    fun undoProjectTreeEdit(projectId: String, expectedHubGen: Long? = null) =
        knowledgeCoordinator.undoProjectTreeEdit(projectId, expectedHubGen)
    fun removeKnowledgeRelatedLink(
        entryKind: KnowledgeKind,
        entryId: String,
        linkKind: KnowledgeKind,
        linkId: String,
        lockLists: Boolean,
        expectedHubGen: Long? = null,
    ) = knowledgeCoordinator.removeRelatedLink(entryKind, entryId, linkKind, linkId, lockLists, expectedHubGen)
    fun restoreKnowledgeRelatedLink(
        entryKind: KnowledgeKind,
        entryId: String,
        linkKind: KnowledgeKind,
        linkId: String,
        expectedHubGen: Long? = null,
    ) = knowledgeCoordinator.restoreRelatedLink(entryKind, entryId, linkKind, linkId, expectedHubGen)
    fun reloadProjectLessons(projectId: String, expectedHubGen: Long? = null) =
        knowledgeCoordinator.loadProjectLessons(projectId, expectedHubGen)
    fun editProjectLesson(projectId: String, lessonId: String, text: String, expectedHubGen: Long? = null) =
        knowledgeCoordinator.editProjectLesson(projectId, lessonId, text, expectedHubGen)
    fun deleteProjectLesson(projectId: String, lessonId: String, expectedHubGen: Long? = null) =
        knowledgeCoordinator.deleteProjectLesson(projectId, lessonId, expectedHubGen)
    fun setKnowledgeTopicsCurationEnabled(enabled: Boolean, expectedHubGen: Long? = null) =
        knowledgeCoordinator.setTopicsCurationEnabled(enabled, expectedHubGen)

    // ---- Native Extensions Manager (Wave 33) ----

    fun refreshGlobalExtensionAutoUpgrades(expectedHubGen: Long? = null) =
        extensionsCoordinator.refreshGlobalAutoUpgrades(expectedHubGen)
    fun setGlobalExtensionAutoUpgrades(
        auto: Boolean,
        expectedHubGen: Long? = null,
        expectedOwner: String? = null,
        expectedOwnerEpoch: Long? = null,
    ) = extensionsCoordinator.setGlobalAutoUpgrades(
        auto = auto,
        expectedHubGen = expectedHubGen,
        expectedOwner = expectedOwner,
        expectedOwnerEpoch = expectedOwnerEpoch,
    )
    fun openExtensionDetail(id: String, expectedHubGen: Long? = null, manager: String? = null) {
        extensionsCoordinator.openExtension(id, expectedHubGen, manager)
        extensionMarketsCoordinator.dismissMismatchedUninstallPrompt(
            extensionId = id,
            owner = manager ?: _state.value.extensions.selectedExtensionManager,
            expectedHubGen = expectedHubGen,
        )
    }
    fun reloadExtensionDetail(expectedHubGen: Long? = null) =
        extensionsCoordinator.reloadSelectedExtension(expectedHubGen)
    fun closeExtensionDetail(expectedHubGen: Long? = null) {
        extensionsCoordinator.closeExtension(expectedHubGen)
        extensionMarketsCoordinator.dismissMismatchedUninstallPrompt(
            extensionId = null,
            owner = null,
            expectedHubGen = expectedHubGen,
        )
    }
    fun dismissExtensionFeedback(expectedHubGen: Long? = null) =
        extensionsCoordinator.dismissFeedback(expectedHubGen)
    fun dismissExtensionCascadePrompt(expectedHubGen: Long? = null) =
        extensionsCoordinator.dismissCascadePrompt(expectedHubGen)
    fun setExtensionEnabled(
        id: String,
        enabled: Boolean,
        cascade: Boolean = false,
        packConfirmed: Boolean = false,
        expectedHubGen: Long? = null,
        expectedCascadeToken: Long? = null,
    ) = extensionsCoordinator.requestSetEnabled(
        id = id,
        enabled = enabled,
        cascade = cascade,
        packConfirmed = packConfirmed,
        expectedHubGen = expectedHubGen,
        expectedCascadeToken = expectedCascadeToken,
    )
    fun setExtensionAutoUpgrade(id: String, auto: Boolean, expectedHubGen: Long? = null) =
        extensionsCoordinator.setAutoUpgrade(id, auto, expectedHubGen)
    fun setExtensionContribution(
        id: String,
        point: String,
        contributionId: String,
        enabled: Boolean,
        expectedHubGen: Long? = null,
    ) = extensionsCoordinator.setContribution(id, point, contributionId, enabled, expectedHubGen)
    fun updateExtensionDraftField(
        path: List<String>,
        value: kotlinx.serialization.json.JsonElement?,
        expectedHubGen: Long? = null,
    ) = extensionsCoordinator.updateDraftField(path, value, expectedHubGen)
    fun saveExtensionConfigFieldImmediately(
        id: String,
        path: List<String>,
        value: kotlinx.serialization.json.JsonElement?,
        expectedHubGen: Long? = null,
    ) = extensionsCoordinator.saveConfigFieldImmediately(id, path, value, expectedHubGen)
    fun updateExtensionDraftNumber(
        path: List<String>,
        rawText: String,
        integer: Boolean,
        expectedHubGen: Long? = null,
    ) = extensionsCoordinator.updateDraftNumber(path, rawText, integer, expectedHubGen)
    fun resetExtensionDraft(expectedHubGen: Long? = null) =
        extensionsCoordinator.resetDraftToSaved(expectedHubGen)
    fun saveExtensionConfig(id: String, expectedHubGen: Long? = null) =
        extensionsCoordinator.saveConfig(id, expectedHubGen)
    fun discardExtensionConflictDraftAndReload(id: String, expectedHubGen: Long? = null) =
        extensionsCoordinator.discardConflictDraftAndLoadLatest(id, expectedHubGen)
    fun setExtensionSecret(
        id: String,
        name: String,
        value: String,
        isReference: Boolean = false,
        expectedHubGen: Long? = null,
    ) = extensionsCoordinator.setSecret(id, name, value, isReference, expectedHubGen)
    fun clearExtensionSecret(id: String, name: String, expectedHubGen: Long? = null) =
        extensionsCoordinator.clearSecret(id, name, expectedHubGen)
    fun removeExtensionHandoffRule(id: String, ruleId: String, expectedHubGen: Long? = null) =
        extensionsCoordinator.removeHandoffRule(id, ruleId, expectedHubGen)

    // ---- Native Extension Markets & Catalog (Wave 34) ----

    fun selectExtensionsTab(tab: SpatialExtensionsTab, expectedHubGen: Long? = null) =
        extensionMarketsCoordinator.selectTab(tab, expectedHubGen)
    fun setExtensionMarketsRegistryOpen(open: Boolean, expectedHubGen: Long? = null) =
        extensionMarketsCoordinator.setMarketsRegistryOpen(open, expectedHubGen)
    fun dismissExtensionMarketFeedback(expectedHubGen: Long? = null) =
        extensionMarketsCoordinator.dismissFeedback(expectedHubGen)
    fun dismissExtensionPartialUninstall(expectedHubGen: Long? = null) =
        extensionMarketsCoordinator.dismissPartialUninstall(expectedHubGen)
    fun dismissExtensionRemovalWarnings(expectedHubGen: Long? = null) =
        extensionMarketsCoordinator.dismissRemovalWarnings(expectedHubGen)
    fun updateExtensionCatalogQuery(query: String, expectedHubGen: Long? = null) =
        extensionMarketsCoordinator.updateCatalogQuery(query, expectedHubGen)
    fun selectExtensionCatalogMarket(marketId: String?, expectedHubGen: Long? = null) =
        extensionMarketsCoordinator.selectCatalogMarket(marketId, expectedHubGen)
    fun refreshExtensionCatalog(forceRefresh: Boolean = false, expectedHubGen: Long? = null) =
        extensionMarketsCoordinator.refreshCatalog(forceRefresh = forceRefresh, debounce = false, expectedHubGen = expectedHubGen)
    fun addExtensionMarket(
        spec: String,
        token: String? = null,
        expectedHubGen: Long? = null,
        expectedOwner: String? = null,
        expectedOwnerEpoch: Long? = null,
    ) = extensionMarketsCoordinator.addMarket(spec, token, expectedHubGen, expectedOwner, expectedOwnerEpoch)
    fun refreshExtensionMarket(
        marketId: String,
        expectedHubGen: Long? = null,
        expectedOwner: String? = null,
        expectedOwnerEpoch: Long? = null,
    ) = extensionMarketsCoordinator.refreshMarket(marketId, expectedHubGen, expectedOwner, expectedOwnerEpoch)
    fun setExtensionMarketToken(
        marketId: String,
        token: String,
        expectedHubGen: Long? = null,
        expectedOwner: String? = null,
        expectedOwnerEpoch: Long? = null,
    ) = extensionMarketsCoordinator.setMarketToken(marketId, token, expectedHubGen, expectedOwner, expectedOwnerEpoch)
    fun removeExtensionMarket(
        marketId: String,
        expectedHubGen: Long? = null,
        expectedOwner: String? = null,
        expectedOwnerEpoch: Long? = null,
    ) = extensionMarketsCoordinator.removeMarket(marketId, expectedHubGen, expectedOwner, expectedOwnerEpoch)
    fun startExtensionMarketPreview(
        market: String,
        extensionId: String,
        upgradeOf: String? = null,
        expectedHubGen: Long? = null,
        targetOwner: String? = null,
        defaultManagerOnly: Boolean = false,
        expectedOwnerEpoch: Long? = null,
    ) = extensionMarketsCoordinator.startPreview(
        market = market,
        extensionId = extensionId,
        upgradeOf = upgradeOf,
        expectedHubGen = expectedHubGen,
        targetOwner = targetOwner,
        defaultManagerOnly = defaultManagerOnly,
        expectedOwnerEpoch = expectedOwnerEpoch,
    )
    fun confirmExtensionMarketPreview(expectedHubGen: Long? = null, expectedConsent: SpatialPreviewConsent? = null) =
        extensionMarketsCoordinator.confirmPreview(expectedHubGen, expectedConsent)
    fun dismissExtensionMarketPreview(expectedHubGen: Long? = null) =
        extensionMarketsCoordinator.dismissPreview(expectedHubGen)
    fun retryExtensionMarketOperation(expectedHubGen: Long? = null) =
        extensionMarketsCoordinator.retryActiveOperation(expectedHubGen)
    fun cancelExtensionMarketOperation(expectedHubGen: Long? = null) =
        extensionMarketsCoordinator.cancelActiveOperation(expectedHubGen)
    fun openExtensionUninstallPrompt(
        extensionId: String,
        extensionName: String,
        isPack: Boolean? = null,
        expectedHubGen: Long? = null,
        targetOwner: String? = null,
        defaultManagerOnly: Boolean = false,
        expectedOwnerEpoch: Long? = null,
    ) = extensionMarketsCoordinator.openUninstallPrompt(
        extensionId = extensionId,
        extensionName = extensionName,
        isPack = isPack,
        expectedHubGen = expectedHubGen,
        targetOwner = targetOwner,
        defaultManagerOnly = defaultManagerOnly,
        expectedOwnerEpoch = expectedOwnerEpoch,
    )
    fun updateExtensionUninstallOptions(
        keepData: Boolean,
        includeMembers: Boolean,
        expectedHubGen: Long? = null,
        expectedPromptToken: Long? = null,
    ) = extensionMarketsCoordinator.updateUninstallOptions(keepData, includeMembers, expectedHubGen, expectedPromptToken)
    fun dismissExtensionUninstallPrompt(expectedHubGen: Long? = null, expectedPromptToken: Long? = null) =
        extensionMarketsCoordinator.dismissUninstallPrompt(expectedHubGen, expectedPromptToken)
    fun confirmExtensionUninstall(cascade: Boolean = false, expectedHubGen: Long? = null, expectedPromptToken: Long? = null) =
        extensionMarketsCoordinator.confirmUninstall(cascade, expectedHubGen, expectedPromptToken)

    // ---- Native Deep Todos Workbench (Wave 35) ----

    fun dismissTodosFeedback(expectedHubGen: Long? = null) =
        todosCoordinator.dismissFeedback(expectedHubGen)
    fun loadTodoDetail(todoId: String, force: Boolean = false, expectedHubGen: Long? = null) =
        todosCoordinator.loadTodoDetail(todoId, force, expectedHubGen)
    fun updateTodoDetails(todoId: String, title: String?, notes: String?, expectedHubGen: Long? = null) =
        todosCoordinator.updateTodoDetails(todoId, title, notes, expectedHubGen)
    fun setTodoPriority(todoId: String, priority: String, expectedHubGen: Long? = null) =
        todosCoordinator.setTodoPriority(todoId, priority, expectedHubGen)
    fun setTodoDueDay(todoId: String, day: java.time.LocalDate, expectedHubGen: Long? = null) =
        todosCoordinator.setTodoDueDay(todoId, day, expectedHubGen)
    fun clearTodoDue(todoId: String, expectedHubGen: Long? = null) =
        todosCoordinator.clearTodoDue(todoId, expectedHubGen)
    fun setTodoSeen(todoId: String, seen: Boolean, expectedHubGen: Long? = null) =
        todosCoordinator.setTodoSeen(todoId, seen, expectedHubGen)
    fun deleteTodo(todoId: String, expectedHubGen: Long? = null) =
        todosCoordinator.deleteTodo(todoId, expectedHubGen)
    fun loadMoreDoneTodoHistory(expectedHubGen: Long? = null) =
        todosCoordinator.loadMoreDoneHistory(expectedHubGen)
    fun loadTodoDecisions(todoId: String, force: Boolean = false, expectedHubGen: Long? = null) =
        todosCoordinator.loadTodoDecisions(todoId, force, expectedHubGen)
    fun addTodoDecision(
        todoId: String,
        question: String,
        choice: String,
        reason: String = "",
        supersedesId: String = "",
        expectedHubGen: Long? = null,
    ) = todosCoordinator.addTodoDecision(todoId, question, choice, reason, supersedesId, expectedHubGen)
    fun setTodoBatchQueueOpen(open: Boolean, expectedHubGen: Long? = null) =
        todosCoordinator.setBatchQueueOpen(open, expectedHubGen)
    fun stageTodoBatchDecisionOption(roundKey: String, option: String?, expectedHubGen: Long? = null) =
        todosCoordinator.stageBatchDecisionOption(roundKey, option, expectedHubGen)
    fun stageTodoBatchDecisionReply(roundKey: String, reply: String, expectedHubGen: Long? = null) =
        todosCoordinator.stageBatchDecisionReply(roundKey, reply, expectedHubGen)
    fun submitStagedTodoBatchDecisions(expectedHubGen: Long? = null) =
        todosCoordinator.submitStagedBatchDecisions(expectedHubGen)
    fun checkTaskWatch(todoId: String, parkAt: String, expectedHubGen: Long? = null) =
        todosCoordinator.checkTaskWatch(todoId, parkAt, expectedHubGen)
    fun stopTaskWatch(todoId: String, parkAt: String, expectedHubGen: Long? = null) =
        todosCoordinator.stopTaskWatch(todoId, parkAt, expectedHubGen)

    // ---- Native Deep Inbox Workbench (Wave 36) ----

    fun dismissInboxFeedback(expectedHubGen: Long? = null) =
        inboxCoordinator.dismissFeedback(expectedHubGen)
    fun collectInboxNow(expectedHubGen: Long? = null) =
        inboxCoordinator.collectNow(expectedHubGen)
    fun loadInboxFolders(force: Boolean = false, expectedHubGen: Long? = null) =
        inboxCoordinator.loadFolders(force, expectedHubGen)
    fun setInboxFolderFilter(filter: String, expectedHubGen: Long? = null) =
        inboxCoordinator.setFolderFilter(filter, expectedHubGen)
    fun moveInboxItemFolder(itemId: String, move: persona.core.contracts.InboxFolderMove, expectedHubGen: Long? = null) =
        inboxCoordinator.moveItemFolder(itemId, move, expectedHubGen)
    fun draftInboxReply(itemId: String, instruction: String = "", expectedHubGen: Long? = null) =
        inboxCoordinator.draftReply(itemId, instruction, expectedHubGen)
    fun clearInboxGeneratedDraft(itemId: String, expectedHubGen: Long? = null) =
        inboxCoordinator.clearGeneratedDraft(itemId, expectedHubGen)
    fun actOnInboxSuggestion(
        itemId: String,
        version: Long,
        action: String,
        text: String? = null,
        expectedHubGen: Long? = null,
    ) = inboxCoordinator.actOnSuggestion(itemId, version, action, text, expectedHubGen)
    fun bulkActOnInboxItems(
        itemIds: List<String>,
        action: persona.core.contracts.api.InboxBulkAction,
        expectedHubGen: Long? = null,
    ) = inboxCoordinator.bulkActOnItems(itemIds, action, expectedHubGen)
    fun undoLastInboxBulk(expectedHubGen: Long? = null) =
        inboxCoordinator.undoLastBulk(expectedHubGen)
    fun setInboxMutesPanelOpen(open: Boolean, expectedHubGen: Long? = null) =
        inboxCoordinator.setMutesPanelOpen(open, expectedHubGen)
    fun loadInboxMutes(force: Boolean = false, expectedHubGen: Long? = null) =
        inboxCoordinator.loadMutes(force, expectedHubGen)
    fun muteInboxItem(itemId: String, tag: String, expectedHubGen: Long? = null) =
        inboxCoordinator.muteItem(itemId, tag, expectedHubGen)
    fun unmuteInboxSource(muteId: String, manager: String? = null, expectedHubGen: Long? = null) =
        inboxCoordinator.unmute(muteId, manager, expectedHubGen)
    fun createTaskFromInboxItem(
        itemId: String,
        title: String,
        notes: String = "",
        markDone: Boolean = false,
        expectedHubGen: Long? = null,
    ) = inboxCoordinator.createTaskFromItem(itemId, title, notes, markDone, expectedHubGen)
    fun loadPersonalTodoSections(manager: String? = null, force: Boolean = false, expectedHubGen: Long? = null) =
        inboxCoordinator.loadPersonalTodoSections(manager = manager, force = force, expectedHubGen = expectedHubGen)
    fun createPersonalTodoFromInboxItem(
        itemId: String,
        title: String,
        dueDate: String? = null,
        section: String? = null,
        expectedHubGen: Long? = null,
    ) = inboxCoordinator.createPersonalTodoFromItem(itemId, title, dueDate, section, expectedHubGen)
    fun handOffInboxItem(itemId: String, text: String, expectedHubGen: Long? = null) =
        inboxCoordinator.handOffItem(itemId, text, expectedHubGen)
    fun refreshSessionFiles(sessionKey: SessionKey, expectedHubGen: Long? = null) =
        knowledgeAndFilesCoordinator.refreshSessionFiles(sessionKey, expectedHubGen)
    fun toggleSessionFileDiff(sessionKey: SessionKey, path: String, staged: Boolean, expectedHubGen: Long? = null) =
        knowledgeAndFilesCoordinator.toggleSessionFileDiff(sessionKey, path, staged, expectedHubGen)
    fun selectSessionFilesTab(sessionKey: SessionKey, tab: SpatialSessionFilesTab, expectedHubGen: Long? = null) =
        knowledgeAndFilesCoordinator.selectSessionFilesTab(sessionKey, tab, expectedHubGen)
    fun browseSessionDirectory(
        sessionKey: SessionKey,
        path: String? = null,
        forceRefresh: Boolean = false,
        expectedHubGen: Long? = null,
    ) = knowledgeAndFilesCoordinator.browseSessionDirectory(sessionKey, path, forceRefresh, expectedHubGen)
    fun navigateSessionDirectoryUp(sessionKey: SessionKey, expectedHubGen: Long? = null) =
        knowledgeAndFilesCoordinator.navigateSessionDirectoryUp(sessionKey, expectedHubGen)
    fun updateSessionFileSearch(sessionKey: SessionKey, query: String, expectedHubGen: Long? = null) =
        knowledgeAndFilesCoordinator.updateSessionFileSearch(sessionKey, query, expectedHubGen)
    fun openSessionFilePreview(sessionKey: SessionKey, path: String, expectedHubGen: Long? = null) =
        knowledgeAndFilesCoordinator.openSessionFilePreview(sessionKey, path, expectedHubGen)
    fun closeSessionFilePreview(sessionKey: SessionKey, expectedHubGen: Long? = null) =
        knowledgeAndFilesCoordinator.closeSessionFilePreview(sessionKey, expectedHubGen)

    fun dismissSessionGitWriteFeedback(sessionKey: SessionKey, expectedHubGen: Long? = null) =
        sessionGitWriteCoordinator.dismissFeedback(sessionKey, expectedHubGen)
    fun stageSessionGitFiles(
        sessionKey: SessionKey,
        paths: List<String>,
        unstage: Boolean = false,
        expectedHubGen: Long? = null,
    ) = sessionGitWriteCoordinator.stageFiles(sessionKey, paths, unstage, expectedHubGen)
    fun stageAllSessionGitFiles(sessionKey: SessionKey, unstage: Boolean, expectedHubGen: Long? = null) =
        sessionGitWriteCoordinator.stageAll(sessionKey, unstage, expectedHubGen)
    fun commitSessionGitChanges(sessionKey: SessionKey, message: String, expectedHubGen: Long? = null) =
        sessionGitWriteCoordinator.commitChanges(sessionKey, message, expectedHubGen)
    fun pullSessionGitBranch(sessionKey: SessionKey, expectedHubGen: Long? = null) =
        sessionGitWriteCoordinator.pullBranch(sessionKey, expectedHubGen)
    fun pushSessionGitBranch(
        sessionKey: SessionKey,
        setUpstream: Boolean = false,
        expectedHubGen: Long? = null,
    ) = sessionGitWriteCoordinator.pushBranch(sessionKey, setUpstream, expectedHubGen)
    fun loadSessionGitBranches(sessionKey: SessionKey, expectedHubGen: Long? = null) =
        sessionGitWriteCoordinator.loadBranches(sessionKey, expectedHubGen)
    fun switchOrCreateSessionGitBranch(
        sessionKey: SessionKey,
        branch: String,
        create: Boolean = false,
        from: String? = null,
        expectedHubGen: Long? = null,
    ) = sessionGitWriteCoordinator.switchOrCreateBranch(sessionKey, branch, create, from, expectedHubGen)
    fun loadSessionGitStashes(sessionKey: SessionKey, expectedHubGen: Long? = null) =
        sessionGitWriteCoordinator.loadStashes(sessionKey, expectedHubGen)
    fun pushSessionGitStash(
        sessionKey: SessionKey,
        message: String? = null,
        includeUntracked: Boolean = true,
        expectedHubGen: Long? = null,
    ) = sessionGitWriteCoordinator.pushStash(sessionKey, message, includeUntracked, expectedHubGen)
    fun mutateSessionGitStash(
        sessionKey: SessionKey,
        entry: SessionGitStashEntry,
        op: SessionGitStashOp,
        expectedHubGen: Long? = null,
    ) = sessionGitWriteCoordinator.mutateStash(sessionKey, entry, op, expectedHubGen)
    fun loadSessionGitPullRequest(sessionKey: SessionKey, expectedHubGen: Long? = null) =
        sessionGitWriteCoordinator.loadPullRequest(sessionKey, expectedHubGen)
    fun createSessionGitPullRequest(
        sessionKey: SessionKey,
        title: String,
        body: String = "",
        base: String? = null,
        draft: Boolean = false,
        expectedHubGen: Long? = null,
    ) = sessionGitWriteCoordinator.createPullRequest(sessionKey, title, body, base, draft, expectedHubGen)
    fun mergeSessionGitPullRequest(
        sessionKey: SessionKey,
        number: Int,
        method: SessionGitMergeMethod?,
        auto: Boolean = false,
        autoOff: Boolean = false,
        expectedHubGen: Long? = null,
    ) = sessionGitWriteCoordinator.mergePullRequest(sessionKey, number, method, auto, autoOff, expectedHubGen)

    fun refreshHubParity(
        automatic: Boolean = false,
        expectedHubGen: Long? = null,
    ) {
        parityCoordinator.refreshHubParity(coalesceIfActive = automatic, expectedHubGen = expectedHubGen)
        machineMetricsCoordinator.refreshNonHourHistories(expectedHubGen = expectedHubGen, coalesceIfActive = automatic)
    }

    /**
     * Explicit refresh for the Machines workbench toolbar: refreshes parity/telemetry, retries
     * expanded gateway quotas, and triggers a generation- and revocation-fenced live snapshot
     * refresh so any pending machine removal or roster drift recovers cleanly.
     */
    fun refreshMachinesWorkbench(expectedHubGen: Long? = null) {
        val (capturedGen, liveRefreshGen) = synchronized(runtime.hubStorageLock) {
            val curGen = runtime.lifecycleGen
            if (expectedHubGen != null && curGen != expectedHubGen) {
                null to null
            } else {
                when (val mode = _state.value.workspaceMode) {
                    WorkspaceMode.Demo -> curGen to null
                    WorkspaceMode.Unpaired -> null to null
                    is WorkspaceMode.Live -> {
                        val revoked = mode.connectionState == ConnectionState.Revoked ||
                            runtime.activeLiveConnection?.state?.value == ConnectionState.Revoked
                        if (revoked) null to null else curGen to curGen
                    }
                }
            }
        }
        if (capturedGen == null) return
        refreshHubParity(automatic = false, expectedHubGen = capturedGen)
        if (_state.value.machineManagement.gatewayQuotas.expanded) {
            machineManagementCoordinator.refreshGatewayQuotas(forceRefresh = true, expectedHubGen = capturedGen)
        }
        if (liveRefreshGen != null) {
            val testOverride = snapshotRefreshOverrideForTest
            if (testOverride != null) {
                testOverride(liveRefreshGen, null)
            } else {
                connectionCoordinator.requestLiveSnapshotRefresh(liveRefreshGen, null)
            }
        }
    }
    fun setInboxItemDone(itemId: String, done: Boolean) = parityCoordinator.setInboxItemDone(itemId, done)
    fun loadInboxThread(itemId: String, feedId: String? = null, expectedHubGen: Long? = null) =
        parityCoordinator.loadInboxThread(itemId, feedId, expectedHubGen)
    fun replyToInboxItem(itemId: String, feedId: String? = null, text: String) =
        parityCoordinator.replyToInboxItem(itemId, feedId, text)
    fun loadInboxDoneHistory(limit: Int = 30) = parityCoordinator.loadInboxDoneHistory(limit)
    fun createTodo(title: String) = parityCoordinator.createTodo(title)
    fun setTodoDone(todoId: String, done: Boolean) = parityCoordinator.setTodoDone(todoId, done)
    fun retryTodoTask(todoId: String) = parityCoordinator.retryTodoTask(todoId)
    fun answerTodoAsk(todoId: String, askedAt: String, optionLabel: String) =
        parityCoordinator.answerTodoAsk(todoId, askedAt, optionLabel)
    fun startTodoPlan(planId: String, todoId: String) =
        parityCoordinator.resolveTodoPlan(planId = planId, todoId = todoId, start = true)
    fun dismissTodoPlan(planId: String, todoId: String) =
        parityCoordinator.resolveTodoPlan(planId = planId, todoId = todoId, start = false)
    fun acceptTodoDelivery(todoId: String, askedAt: String) =
        parityCoordinator.acceptTodoDelivery(todoId, askedAt)
    fun refreshSecondOpinionStatus(targetKey: String, manager: String? = null) =
        approvalCoordinator.refreshSecondOpinionStatus(targetKey, manager)
    fun requestSecondOpinion(
        targetKey: String,
        request: persona.core.contracts.SecondOpinionRequest,
        manager: String? = null,
    ) = approvalCoordinator.requestSecondOpinion(targetKey, request, manager)
    fun refreshSavedPrompts(expectedHubGen: Long? = null) = savedPromptsCoordinator.refreshSavedPrompts(expectedHubGen)
    fun saveSavedPrompt(id: String?, name: String, text: String, expectedHubGen: Long? = null) =
        savedPromptsCoordinator.saveSavedPrompt(id = id, rawName = name, rawText = text, expectedHubGen = expectedHubGen)
    fun deleteSavedPrompt(
        id: String,
        expectedName: String? = null,
        expectedText: String? = null,
        expectedHubGen: Long? = null,
    ) = savedPromptsCoordinator.deleteSavedPrompt(id, expectedName, expectedText, expectedHubGen)
    fun moveSavedPrompt(id: String, delta: Int, expectedHubGen: Long? = null) =
        savedPromptsCoordinator.moveSavedPrompt(id, delta, expectedHubGen)
    fun refreshStarredIndex(expectedHubGen: Long? = null) = starredMessagesCoordinator.refreshStarredIndex(expectedHubGen)
    fun refreshStarredList(clearMutationError: Boolean = false, expectedHubGen: Long? = null) =
        starredMessagesCoordinator.refreshStarredList(clearMutationError, expectedHubGen)
    fun retryStarredMutationOrRefresh(expectedHubGen: Long? = null) =
        starredMessagesCoordinator.retryFailedMutationOrRefresh(expectedHubGen)
    fun toggleMessageStar(
        session: Session,
        row: TranscriptRow.MessageRow,
        speakerFallback: String,
        expectedHubGen: Long? = null,
    ) = starredMessagesCoordinator.toggleStar(session, row, speakerFallback, expectedHubGen)
    fun unstarSnapshot(
        snapshot: persona.core.contracts.api.StarredSnapshot,
        expectedHubGen: Long? = null,
    ) = starredMessagesCoordinator.unstarSnapshot(snapshot, expectedHubGen)
    fun openStarredSnapshot(
        snapshot: persona.core.contracts.api.StarredSnapshot,
        expectedHubGen: Long? = null,
    ) = starredMessagesCoordinator.openStarredSnapshot(snapshot, expectedHubGen)
    fun clearHighlightedMessage() {
        _state.update { if (it.highlightedMessageTarget != null) it.copy(highlightedMessageTarget = null) else it }
    }
    fun createNewAssistantChat() = parityCoordinator.createNewAssistantChat()
    fun createNewAssistantChat(expectedHubGen: Long) = parityCoordinator.createNewAssistantChat(expectedHubGen)
    suspend fun loadChatImage(
        sessionKey: SessionKey,
        itemId: String,
        expectedHubGen: Long? = null,
    ): ByteArray? = parityCoordinator.loadChatImage(sessionKey, itemId, expectedHubGen)
    suspend fun searchAssistantChats(
        query: String,
        limit: Int = 20,
        expectedHubGen: Long? = null,
    ): List<AssistantSearchResult> = parityCoordinator.searchAssistantChats(query, limit, expectedHubGen)

    // ---- Settings, Quick Switcher, Workspace Restore & Back Navigation ----

    fun openSettings(section: SettingsSection = SettingsSection.Connection) {
        sessionStreamCoordinator.bumpTerminalNavigationToken()
        if (_state.value.subwindowMode is SubwindowMode.AgentInspector ||
            _state.value.subwindowMode is SubwindowMode.TerminalPane
        ) closeSubwindow()
        synchronized(runtime.hubStorageLock) {
            _state.update { it.copy(settingsOpen = true, settingsSection = section, activeWebDestination = null) }
            workspaceCoordinator.reconcileMachinesPeriodicRefreshLocked()
        }
        if (section != SettingsSection.Connection) {
            serverSettingsCoordinator.stopActiveUpdateCheck()
        }
        swarmBoardCoordinator.reconcileVisibility()
    }

    fun closeSettings() {
        synchronized(runtime.hubStorageLock) {
            _state.update { it.copy(settingsOpen = false) }
            workspaceCoordinator.reconcileMachinesPeriodicRefreshLocked()
        }
        serverSettingsCoordinator.stopActiveUpdateCheck()
        swarmBoardCoordinator.reconcileVisibility()
        connectionCoordinator.resumeDeferredStartupRestoreIfIdle()
    }

    fun setPreferMacDesktopWebShell(enabled: Boolean) {
        _state.update { it.copy(preferMacDesktopWebShell = enabled) }
    }

    fun switchToNativeSpatialUi() = setPreferMacDesktopWebShell(false)

    fun navigateDesktopWebRoute(route: String) {
        val normalized = DemoWebAssetServer.normalizeSpaRoute(route) ?: return
        _state.update {
            it.copy(
                webShellRoute = normalized,
                webShellRouteEpoch = it.webShellRouteEpoch + 1L,
            )
        }
    }

    // ---- Native Agent Mode Controls (Wave 15, strictly Agents surfaces) ----

    internal var chatActionsOverrideForTest: persona.core.contracts.api.ChatActions?
        get() = agentModesCoordinator.chatActionsOverride
        set(value) {
            agentModesCoordinator.chatActionsOverride = value
            transcriptMutationsCoordinator.chatActionsOverride = value
        }

    // ---- Wave 39: Native Transcript Mutations, Queue & Undelivered Recovery ----

    fun removeQueuedMessage(sessionKey: SessionKey, removeIndex: Int, expectedHubGen: Long? = null) =
        transcriptMutationsCoordinator.removeQueuedMessage(sessionKey, removeIndex, expectedHubGen)

    fun sendQueuedNow(sessionKey: SessionKey, expectedHubGen: Long? = null) =
        transcriptMutationsCoordinator.sendQueuedNow(sessionKey, expectedHubGen)

    fun retryUndeliveredMessage(sessionKey: SessionKey, messageId: String, expectedHubGen: Long? = null) =
        transcriptMutationsCoordinator.retryUndelivered(sessionKey, messageId, expectedHubGen)

    fun deleteUndeliveredMessage(sessionKey: SessionKey, messageId: String, expectedHubGen: Long? = null) =
        transcriptMutationsCoordinator.deleteUndelivered(sessionKey, messageId, expectedHubGen)

    fun stopBackgroundAndSendUndelivered(sessionKey: SessionKey, messageId: String, expectedHubGen: Long? = null) =
        transcriptMutationsCoordinator.stopBackgroundAndSendUndelivered(sessionKey, messageId, expectedHubGen)

    fun forkSessionAtItem(sessionKey: SessionKey, itemId: String, expectedHubGen: Long? = null) =
        transcriptMutationsCoordinator.forkAtItem(sessionKey, itemId, expectedHubGen)

    fun rewindSessionToMessage(
        sessionKey: SessionKey,
        row: TranscriptRow.MessageRow,
        restore: persona.core.contracts.api.RewindRestore,
        expectedHubGen: Long? = null,
    ) = transcriptMutationsCoordinator.rewindToMessage(sessionKey, row, restore, expectedHubGen)

    fun editSessionMessageInPlace(
        sessionKey: SessionKey,
        row: TranscriptRow.MessageRow,
        newText: String,
        expectedHubGen: Long? = null,
    ) = transcriptMutationsCoordinator.editMessageInPlace(sessionKey, row, newText, expectedHubGen)

    fun retryPendingEditedMessageSend(sessionKey: SessionKey, expectedHubGen: Long? = null) =
        transcriptMutationsCoordinator.retryPendingEditedSend(sessionKey, expectedHubGen)

    fun dismissTranscriptMutationFeedback(sessionKey: SessionKey, expectedHubGen: Long? = null) =
        transcriptMutationsCoordinator.dismissFeedback(sessionKey, expectedHubGen)

    /** Optional test seam for raw `/api/v1/sessions/{m}/{s}/items` JSON inspection during Markdown export. */
    @Volatile
    internal var rawItemsJsonFetcherOverrideForTest: (suspend (SessionKey, Int, Int) -> String?)? = null

    /**
     * Resolves Codex `visualization` `{title, path}` metadata for transcript export when any loaded item has
     * `kind == "unknown"` or `"visualization"` (compensating for `ItemSerializer` dropping unknown fields without
     * modifying `android/core`). Makes zero network requests on ordinary conversations without unknown items.
     */
    suspend fun loadExportVisualizationMeta(
        sessionKey: SessionKey,
        items: List<Item>,
        expectedHubGen: Long? = null,
    ): Map<String, SpatialExportVisualizationMeta> {
        val candidates = items.filter { it.kind == "unknown" || it.kind == "visualization" }
        if (candidates.isEmpty()) return emptyMap()
        val minSeq = candidates.minOf { it.seq }
        val maxSeq = candidates.maxOf { it.seq }
        val overrideFetcher = rawItemsJsonFetcherOverrideForTest
        val liveConn = synchronized(runtime.hubStorageLock) {
            if (expectedHubGen != null && runtime.lifecycleGen != expectedHubGen) return emptyMap()
            runtime.activeLiveConnection
        }
        val rawJson = try {
            if (overrideFetcher != null) {
                overrideFetcher(sessionKey, minSeq, maxSeq)
            } else if (liveConn != null) {
                val url = okhttp3.HttpUrl.Builder()
                    .scheme("https")
                    .host("example.com")
                    .addPathSegments("api/v1/sessions")
                    .addPathSegment(sessionKey.machineId)
                    .addPathSegment(sessionKey.sessionId)
                    .addPathSegment("items")
                    .addQueryParameter("from_seq", minSeq.toString())
                    .addQueryParameter("through_seq", maxSeq.toString())
                    .addQueryParameter("lazy_images", "1")
                    .addQueryParameter("fold_work", "1")
                    .build()
                val reqPath = url.encodedPath + "?" + url.encodedQuery
                liveConn.request(reqPath, "GET", null).use { resp ->
                    if (resp.isSuccessful) resp.body?.string() else null
                }
            } else {
                null
            }
        } catch (ce: kotlinx.coroutines.CancellationException) {
            throw ce
        } catch (_: Throwable) {
            null
        } ?: return emptyMap()
        return SpatialTranscriptActionsModel.extractVisualizationMetaFromItemsJson(rawJson)
    }

    fun dismissPendingEditedMessageSend(sessionKey: SessionKey, expectedHubGen: Long? = null) =
        transcriptMutationsCoordinator.dismissPendingEditedSend(sessionKey, expectedHubGen)

    internal var creationServiceOverrideForTest: persona.core.contracts.api.AgentCreationService?
        get() = agentModesCoordinator.creationServiceOverride
        set(value) { agentModesCoordinator.creationServiceOverride = value }

    fun prepareAgentModes(sessionKey: SessionKey, forceRefresh: Boolean = false) =
        agentModesCoordinator.prepareForSession(sessionKey, forceRefresh)

    fun setAgentPermissionMode(sessionKey: SessionKey, mode: String, expectedHubGen: Long? = null) =
        agentModesCoordinator.setPermissionMode(sessionKey, mode, expectedHubGen)

    fun setAgentModelAndEffort(
        sessionKey: SessionKey,
        modelId: String,
        effort: String?,
        expectedHubGen: Long? = null,
    ) = agentModesCoordinator.setModelAndEffort(sessionKey, modelId, effort, expectedHubGen)

    fun setAgentEffortOnly(sessionKey: SessionKey, effort: String, expectedHubGen: Long? = null) =
        agentModesCoordinator.setEffortOnly(sessionKey, effort, expectedHubGen)

    fun setAgentSpeedTier(sessionKey: SessionKey, speedId: String, expectedHubGen: Long? = null) =
        agentModesCoordinator.setSpeedTier(sessionKey, speedId, expectedHubGen)

    fun setAgentUltracode(sessionKey: SessionKey, enabled: Boolean, expectedHubGen: Long? = null) =
        agentModesCoordinator.setUltracode(sessionKey, enabled, expectedHubGen)

    fun dismissAgentUltracodeLost(sessionKey: SessionKey, expectedHubGen: Long? = null) =
        agentModesCoordinator.dismissUltracodeLost(sessionKey, expectedHubGen)

    fun attachAgentSession(sessionKey: SessionKey, expectedHubGen: Long? = null) =
        agentModesCoordinator.attachSession(sessionKey, expectedHubGen)

    fun verifyUncertainAgentMode(sessionKey: SessionKey) =
        agentModesCoordinator.verifyUncertainModeChange(sessionKey)

    fun dismissAgentModeError(sessionKey: SessionKey) =
        agentModesCoordinator.dismissError(sessionKey)

    // ---- Native Live Swarm Board Monitor (Wave 17) ----

    internal var swarmBoardApiOverrideForTest: persona.core.contracts.api.SwarmBoardApi?
        get() = swarmBoardCoordinator.swarmBoardApiOverride
        set(value) { swarmBoardCoordinator.swarmBoardApiOverride = value }

    internal fun setSwarmPollDelaysForTest(activeMs: Long, catchupMs: Long) {
        swarmBoardCoordinator.pollActiveDelayMs = activeMs
        swarmBoardCoordinator.pollCatchupDelayMs = catchupMs
    }

    internal fun setSwarmProbeClockForTest(cooldownMs: Long, clockMs: () -> Long) {
        swarmBoardCoordinator.probeCooldownMs = cooldownMs
        swarmBoardCoordinator.clockMs = clockMs
    }

    internal fun simulateSwarmHubReconnectedForTest(expectedHubGen: Long? = null) {
        val gen = expectedHubGen ?: synchronized(runtime.hubStorageLock) { runtime.lifecycleGen }
        swarmBoardCoordinator.onHubReconnected(gen)
    }

    internal fun simulateSwarmLiveActivityForTest(expectedHubGen: Long? = null) {
        val gen = expectedHubGen ?: synchronized(runtime.hubStorageLock) { runtime.lifecycleGen }
        swarmBoardCoordinator.reprobeVisibleSessions(gen, force = false)
    }

    internal fun currentHubGenForTest(): Long = synchronized(runtime.hubStorageLock) { runtime.lifecycleGen }

    internal fun openWorkerSessionWithGenForTest(
        sessionKey: SessionKey,
        title: String,
        expectedHubGen: Long,
    ): Boolean = sessionStreamCoordinator.openAgentWorkerSession(
        sessionKey = sessionKey,
        title = title,
        tab = SubwindowTab.Chat,
        expectedHubGen = expectedHubGen,
    )

    internal fun probeSwarmSummaryWithGenForTest(session: Session, force: Boolean = false, expectedHubGen: Long) =
        swarmBoardCoordinator.probeSummary(session, force = force, expectedHubGen = expectedHubGen)

    internal fun ensureStarredStubForTest(sessionKey: SessionKey, title: String) =
        sessionStreamCoordinator.ensureAgentSessionStub(sessionKey, title)

    fun probeSwarmSummary(session: Session, force: Boolean = false, expectedHubGen: Long? = null) =
        swarmBoardCoordinator.probeSummary(session, force = force, expectedHubGen = expectedHubGen)

    fun openSwarmBoard(session: Session, initialMember: String? = null, expectedHubGen: Long? = null) =
        swarmBoardCoordinator.openBoard(session, initialMember = initialMember, expectedHubGen = expectedHubGen)

    fun closeSwarmBoard() = swarmBoardCoordinator.closeBoard()

    fun reconcileSwarmBoardVisibility() = swarmBoardCoordinator.reconcileVisibility()
    fun setMainCockpitSwarmVisible(visible: Boolean) = swarmBoardCoordinator.setMainCockpitVisible(visible)

    fun refreshSwarmBoard() = swarmBoardCoordinator.refreshOpenBoard()

    fun selectSwarmMemberFilter(memberName: String?) =
        swarmBoardCoordinator.selectMemberFilter(memberName)

    fun selectSwarmThreadFilter(threadKey: String?) =
        swarmBoardCoordinator.selectThreadFilter(threadKey)

    fun toggleSwarmOnlyNew() = swarmBoardCoordinator.toggleOnlyNew()

    fun toggleSwarmGoalExpanded() = swarmBoardCoordinator.toggleGoalExpanded()

    fun openSwarmMemberSession(
        member: persona.core.contracts.SwarmMember,
        expectedOpenGeneration: Long? = null,
    ): Boolean = swarmBoardCoordinator.openMemberSession(member, expectedOpenGeneration)

    // ---- Wave 19: Native Server Updates, Paired Devices & Notification Quiet Hours ----

    internal var hubUpdatesOverrideForTest: persona.core.contracts.api.HubUpdates?
        get() = serverSettingsCoordinator.hubUpdatesOverride
        set(value) { serverSettingsCoordinator.hubUpdatesOverride = value }

    internal var deviceSettingsOverrideForTest: persona.core.contracts.api.DeviceSettings?
        get() = serverSettingsCoordinator.deviceSettingsOverride
        set(value) { serverSettingsCoordinator.deviceSettingsOverride = value }

    fun refreshServerUpdates(expectedHubGen: Long? = null) =
        serverSettingsCoordinator.refreshUpdates(expectedHubGen)

    fun checkServerUpdates(expectedHubGen: Long? = null) =
        serverSettingsCoordinator.checkForUpdates(expectedHubGen)

    fun stopServerUpdateCheck(expectedHubGen: Long? = null) =
        serverSettingsCoordinator.stopActiveUpdateCheck(expectedHubGen)

    fun startServerUpdate(
        now: Boolean = false,
        expectedHubGen: Long? = null,
        expectedCandidate: UpdateCandidateFingerprint? = null,
    ) = serverSettingsCoordinator.startServerUpdate(now, expectedHubGen, expectedCandidate)

    fun confirmClientCompatUpdate(
        expectedConfirmToken: String,
        expectedHubGen: Long? = null,
        expectedCandidate: UpdateCandidateFingerprint? = null,
    ) = serverSettingsCoordinator.confirmClientCompatUpdate(expectedConfirmToken, expectedHubGen, expectedCandidate)

    fun dismissClientCompatConfirmation(
        expectedHubGen: Long? = null,
        expectedConfirmToken: String? = null,
        expectedCandidate: UpdateCandidateFingerprint? = null,
    ) = serverSettingsCoordinator.dismissClientCompatConfirmation(expectedHubGen, expectedConfirmToken, expectedCandidate)

    fun setServerAutoUpdate(
        enabled: Boolean,
        expectedHubGen: Long? = null,
        expectedSource: String? = null,
    ) = serverSettingsCoordinator.setAutoUpdateEnabled(enabled, expectedHubGen, expectedSource)

    fun cancelServerUpdate(
        expectedHubGen: Long? = null,
        expectedTarget: UpdateCancelTarget? = null,
    ) = serverSettingsCoordinator.cancelServerUpdate(expectedHubGen, expectedTarget)

    fun refreshPairedDevices(expectedHubGen: Long? = null) =
        serverSettingsCoordinator.refreshPairedDevices(expectedHubGen)

    fun requestRevokePairedDevice(deviceId: String, expectedHubGen: Long? = null) =
        serverSettingsCoordinator.requestRevokeDevice(deviceId, expectedHubGen)

    fun confirmRevokePairedDevice(deviceId: String, expectedHubGen: Long? = null) =
        serverSettingsCoordinator.confirmRevokeDevice(deviceId, expectedHubGen)

    fun dismissRevokePairedDevice(expectedHubGen: Long? = null) =
        serverSettingsCoordinator.dismissRevokeDeviceConfirmation(expectedHubGen)

    fun refreshServerNotifications(expectedHubGen: Long? = null) =
        serverSettingsCoordinator.refreshNotifications(expectedHubGen)

    fun setLowDistractionMode(enabled: Boolean, expectedHubGen: Long? = null) =
        serverSettingsCoordinator.setLowDistraction(enabled, expectedHubGen)

    fun updateQuietHoursDraft(
        draft: QuietHoursDraft?,
        expectedHubGen: Long? = null,
    ) = serverSettingsCoordinator.updateQuietHoursDraft(draft, expectedHubGen)

    fun saveQuietHours(
        enabled: Boolean,
        start: String,
        end: String,
        expectedHubGen: Long? = null,
    ): QuietHoursValidation = serverSettingsCoordinator.saveQuietHours(enabled, start, end, expectedHubGen)

    fun updateServerNotificationPrefs(
        input: Boolean? = null,
        done: persona.core.contracts.api.DoneNotification? = null,
        expectedHubGen: Long? = null,
    ) = serverSettingsCoordinator.updateNotificationPrefs(input, done, expectedHubGen)

    // ---- Wave 40: Native Assistant Thread & Group Management ----

    internal var assistantManagementOverrideForTest: persona.core.contracts.api.AssistantManagement?
        get() = assistantThreadsCoordinator.assistantManagementOverride
        set(value) {
            assistantThreadsCoordinator.assistantManagementOverride = value
            assistantMemoryCoordinator.assistantManagementOverride = value
            assistantRoutinesCoordinator.assistantManagementOverride = value
            assistantModelsCoordinator.assistantManagementOverride = value
            assistantGovernanceCoordinator.assistantManagementOverride = value
        }

    internal var governanceWireClientOverrideForTest: SpatialGovernanceWireClient?
        get() = assistantGovernanceCoordinator.wireClientOverride
        set(value) {
            assistantGovernanceCoordinator.wireClientOverride = value
        }

    internal fun dispatchServerEventForTest(
        event: persona.core.contracts.ServerEvent,
        expectedHubGen: Long? = null,
    ) {
        val gen = expectedHubGen ?: synchronized(runtime.hubStorageLock) { runtime.lifecycleGen }
        sessionStreamCoordinator.eventDispatcher.applyServerEventForTest(event, expectedHubGen = gen)
    }

    internal fun currentExtensionsAuthorityGenForTest(): Long =
        synchronized(runtime.hubStorageLock) { parityCoordinator.currentExtensionsAuthorityGenLocked() }

    internal fun setLiveStateForTest(
        hubGen: Long,
        transform: (SpatialUiState) -> SpatialUiState,
    ) {
        synchronized(runtime.hubStorageLock) {
            runtime.lifecycleGen = hubGen
            _state.update(transform)
        }
    }

    fun refreshAssistantThreads(includeArchived: Boolean = true, expectedHubGen: Long? = null) =
        assistantThreadsCoordinator.refresh(includeArchived = includeArchived, expectedHubGen = expectedHubGen)

    fun openAssistantThread(sessionKey: SessionKey, expectedHubGen: Long? = null) {
        synchronized(runtime.hubStorageLock) {
            if (expectedHubGen != null && runtime.lifecycleGen != expectedHubGen) return
        }
        selectPrimaryDestination(PrimaryDestination.Assistant, expectedHubGen = expectedHubGen)
        selectAssistantSession(sessionKey, expectedHubGen = expectedHubGen)
    }

    fun renameAssistantThread(sessionKey: SessionKey, newTitle: String, expectedHubGen: Long? = null) =
        assistantThreadsCoordinator.renameThread(sessionKey, newTitle, expectedHubGen)

    fun togglePinAssistantThread(sessionKey: SessionKey, expectedHubGen: Long? = null) =
        assistantThreadsCoordinator.togglePinThread(sessionKey, expectedHubGen)

    fun archiveAssistantThread(sessionKey: SessionKey, expectedHubGen: Long? = null) =
        assistantThreadsCoordinator.archiveThread(sessionKey, expectedHubGen)

    fun unarchiveAssistantThread(sessionKey: SessionKey, expectedHubGen: Long? = null) =
        assistantThreadsCoordinator.unarchiveThread(sessionKey, expectedHubGen)

    fun compactAssistantThread(sessionKey: SessionKey, expectedHubGen: Long? = null) =
        assistantThreadsCoordinator.compactThread(sessionKey, expectedHubGen)

    fun deleteAssistantThread(sessionKey: SessionKey, expectedHubGen: Long? = null) =
        assistantThreadsCoordinator.deleteThread(sessionKey, expectedHubGen)

    fun startNewMainAssistantThread(carrySummary: Boolean, expectedHubGen: Long? = null) =
        assistantThreadsCoordinator.startNewMainThread(carrySummary, expectedHubGen)

    fun clearMainAssistantThread(expectedHubGen: Long? = null) =
        assistantThreadsCoordinator.clearMainThread(expectedHubGen)

    fun setAssistantThreadGroup(sessionKey: SessionKey, groupTag: String, expectedHubGen: Long? = null) =
        assistantThreadsCoordinator.setThreadGroup(sessionKey, groupTag, expectedHubGen)

    fun createAssistantGroup(name: String, color: String? = null, expectedHubGen: Long? = null) =
        assistantThreadsCoordinator.createGroup(name, color, expectedHubGen)

    fun renameAssistantGroup(fromTag: String, toName: String, expectedHubGen: Long? = null) =
        assistantThreadsCoordinator.renameGroup(fromTag, toName, expectedHubGen)

    fun reorderAssistantGroup(tag: String, delta: Int, expectedHubGen: Long? = null) =
        assistantThreadsCoordinator.reorderGroup(tag, delta, expectedHubGen)

    fun recolorAssistantGroup(tag: String, color: String, expectedHubGen: Long? = null) =
        assistantThreadsCoordinator.recolorGroup(tag, color, expectedHubGen)

    fun deleteAssistantGroup(tag: String, expectedHubGen: Long? = null) =
        assistantThreadsCoordinator.deleteGroup(tag, expectedHubGen)

    fun dismissAssistantThreadsFeedback(expectedHubGen: Long? = null) =
        assistantThreadsCoordinator.dismissFeedback(expectedHubGen)

    // ---- Wave 41: Native Assistant Memory, Notes, Places & SPACE.md Workbench ----

    fun selectAssistantMemorySection(section: SpatialKnowledgeSection, expectedHubGen: Long? = null) =
        assistantMemoryCoordinator.selectSection(section, expectedHubGen)

    fun refreshAssistantMemory(expectedHubGen: Long? = null) =
        assistantMemoryCoordinator.refresh(expectedHubGen)

    fun dismissAssistantMemoryFeedback(expectedHubGen: Long? = null) =
        assistantMemoryCoordinator.dismissFeedback(expectedHubGen)

    fun saveAssistantNotes(text: String, expectedHubGen: Long? = null) =
        assistantMemoryCoordinator.saveNotes(text, expectedHubGen)

    fun saveAssistantMemoryFile(
        name: String,
        content: String,
        isUpdate: Boolean = false,
        expectedHubGen: Long? = null,
    ) = assistantMemoryCoordinator.saveMemoryFile(name, content, isUpdate = isUpdate, expectedHubGen = expectedHubGen)

    fun editAssistantMemoryCard(
        name: String,
        revision: String,
        title: String?,
        category: String?,
        body: String?,
        expectedHubGen: Long? = null,
    ) = assistantMemoryCoordinator.editMemoryCard(name, revision, title, category, body, expectedHubGen)

    fun deleteAssistantMemoryFile(name: String, expectedHubGen: Long? = null) =
        assistantMemoryCoordinator.deleteMemoryFile(name, expectedHubGen)

    fun undoAssistantMemoryDream(runId: String, expectedHubGen: Long? = null) =
        assistantMemoryCoordinator.undoMemoryDream(runId, expectedHubGen)

    fun saveAssistantPlace(
        id: String,
        name: String,
        address: String,
        latitudeText: String,
        longitudeText: String,
        radiusMeters: Int,
        expectedHubGen: Long? = null,
    ) = assistantMemoryCoordinator.savePlace(id, name, address, latitudeText, longitudeText, radiusMeters, expectedHubGen)

    fun deleteAssistantPlace(id: String, expectedHubGen: Long? = null) =
        assistantMemoryCoordinator.deletePlace(id, expectedHubGen)

    fun selectAssistantTrack(slug: String, expectedHubGen: Long? = null) =
        assistantMemoryCoordinator.selectTrack(slug, expectedHubGen)

    fun reloadAssistantSpaceMd(slug: String, expectedHubGen: Long? = null) =
        assistantMemoryCoordinator.reloadSpaceMd(slug, expectedHubGen)

    fun createAssistantTrack(
        title: String,
        rawSlug: String,
        kind: String,
        description: String = "",
        defaultCategories: List<String> = emptyList(),
        expectedHubGen: Long? = null,
    ) = assistantMemoryCoordinator.createTrack(
        title = title,
        rawSlug = rawSlug,
        kind = kind,
        description = description,
        defaultCategories = defaultCategories,
        expectedHubGen = expectedHubGen,
    )

    fun updateAssistantTrack(
        slug: String,
        revision: Long,
        title: String,
        description: String,
        defaultCategories: List<String>,
        expectedHubGen: Long? = null,
    ) = assistantMemoryCoordinator.updateTrack(slug, revision, title, description, defaultCategories, expectedHubGen)

    fun toggleArchiveAssistantTrack(
        slug: String,
        revision: Long,
        archived: Boolean,
        expectedHubGen: Long? = null,
    ) = assistantMemoryCoordinator.toggleArchiveTrack(slug, revision, archived, expectedHubGen)

    fun saveAssistantSpaceMd(
        slug: String,
        baseDigest: String,
        originalContent: String,
        humanEdits: Map<Int, String>,
        expectedHubGen: Long? = null,
    ) = assistantMemoryCoordinator.saveSpaceMd(slug, baseDigest, originalContent, humanEdits, expectedHubGen)

    // ---- Wave 42: Native Assistant Routines, Schedules, Cron Preview & External Watches ----

    fun refreshAssistantRoutines(expectedHubGen: Long? = null) =
        assistantRoutinesCoordinator.refresh(expectedHubGen)

    fun selectAssistantRoutineTagFilter(tag: String?, expectedHubGen: Long? = null) =
        assistantRoutinesCoordinator.selectTagFilter(tag, expectedHubGen)

    fun dismissAssistantRoutinesFeedback(expectedHubGen: Long? = null) =
        assistantRoutinesCoordinator.dismissFeedback(expectedHubGen)

    fun previewAssistantRoutineCron(expression: String, expectedHubGen: Long? = null) =
        assistantRoutinesCoordinator.previewCron(expression, expectedHubGen)

    fun clearAssistantRoutineCronPreview(expectedHubGen: Long? = null) =
        assistantRoutinesCoordinator.clearCronPreview(expectedHubGen)

    fun saveAssistantRoutine(
        existingTaskId: String?,
        draft: SpatialRoutineDraft,
        expectedHubGen: Long? = null,
    ) = assistantRoutinesCoordinator.saveRoutine(existingTaskId, draft, expectedHubGen)

    fun toggleAssistantRoutineEnabled(taskId: String, enabled: Boolean, expectedHubGen: Long? = null) =
        assistantRoutinesCoordinator.toggleTaskEnabled(taskId, enabled, expectedHubGen)

    fun deleteAssistantRoutine(taskId: String, expectedHubGen: Long? = null) =
        assistantRoutinesCoordinator.deleteTask(taskId, expectedHubGen)

    fun runAssistantRoutineNow(taskId: String, expectedHubGen: Long? = null) =
        assistantRoutinesCoordinator.runTaskNow(taskId, expectedHubGen)

    fun armFreshAssistantRoutineNextRun(taskId: String, expectedHubGen: Long? = null) =
        assistantRoutinesCoordinator.armFreshNextRun(taskId, expectedHubGen)

    fun skipNextAssistantRoutineRun(taskId: String, at: String, expectedHubGen: Long? = null) =
        assistantRoutinesCoordinator.skipNextRun(taskId, at, expectedHubGen)

    fun clearSkipNextAssistantRoutineRun(
        taskId: String,
        at: String,
        token: String,
        expectedHubGen: Long? = null,
    ) = assistantRoutinesCoordinator.clearSkipNextRun(taskId, at, token, expectedHubGen)

    fun revokeAssistantRoutineStartGrant(
        taskId: String,
        kind: String? = null,
        expectedHubGen: Long? = null,
    ) = assistantRoutinesCoordinator.revokeTaskStartGrant(taskId, kind, expectedHubGen)

    fun pauseAssistantWatch(watchId: String, expectedHubGen: Long? = null) =
        assistantRoutinesCoordinator.pauseWatch(watchId, expectedHubGen)

    fun resumeAssistantWatch(watchId: String, expectedHubGen: Long? = null) =
        assistantRoutinesCoordinator.resumeWatch(watchId, expectedHubGen)

    fun deleteAssistantWatch(watchId: String, expectedHubGen: Long? = null) =
        assistantRoutinesCoordinator.deleteWatch(watchId, expectedHubGen)

    // ---- Wave 43: Native Assistant Model Picker, Collaboration Model Roles & Readiness Probe ----

    fun syncAssistantModelsScope(expectedHubGen: Long? = null) =
        assistantModelsCoordinator.syncScope(expectedHubGen = expectedHubGen)

    fun refreshAssistantModels(expectedHubGen: Long? = null, refreshLaunchers: Boolean = false) =
        assistantModelsCoordinator.refresh(expectedHubGen = expectedHubGen, refreshLaunchers = refreshLaunchers)

    fun selectAssistantLauncher(
        launcherName: String,
        refresh: Boolean = false,
        expectedScope: SpatialModelsScopeToken? = null,
        expectedHubGen: Long? = null,
    ) = assistantModelsCoordinator.selectLauncher(
        launcherName = launcherName,
        refresh = refresh,
        expectedHubGen = expectedHubGen,
        expectedScope = expectedScope,
    )

    fun applyAssistantModelPick(
        launcher: String,
        model: String?,
        effort: String?,
        expectedScope: SpatialModelsScopeToken? = null,
        expectedHubGen: Long? = null,
    ) = assistantModelsCoordinator.applyModelPick(launcher, model, effort, expectedHubGen, expectedScope)

    fun confirmPendingAssistantSwitch(
        expectedOperationId: String? = null,
        expectedScope: SpatialModelsScopeToken? = null,
        expectedHubGen: Long? = null,
    ) = assistantModelsCoordinator.confirmPendingSwitch(expectedHubGen, expectedOperationId, expectedScope)

    fun cancelPendingAssistantSwitch(
        expectedOperationId: String? = null,
        expectedHubGen: Long? = null,
    ) = assistantModelsCoordinator.cancelPendingSwitch(expectedHubGen, expectedOperationId)

    fun toggleAssistantModelPickPinned(
        pinned: Boolean,
        expectedScope: SpatialModelsScopeToken? = null,
        expectedHubGen: Long? = null,
    ) = assistantModelsCoordinator.toggleModelPickPinned(pinned, expectedHubGen, expectedScope)

    fun clearAssistantModelPick(
        expectedScope: SpatialModelsScopeToken? = null,
        expectedHubGen: Long? = null,
    ) = assistantModelsCoordinator.clearModelPick(expectedHubGen, expectedScope)

    fun restoreLastGoodAssistantModel(
        expectedScope: SpatialModelsScopeToken? = null,
        expectedHubGen: Long? = null,
    ) = assistantModelsCoordinator.restoreLastGoodModel(expectedHubGen, expectedScope)

    fun saveAssistantModelRole(
        existingId: String?,
        draft: SpatialModelRoleDraft,
        expectedScope: SpatialModelsScopeToken? = null,
        expectedHubGen: Long? = null,
    ) = assistantModelsCoordinator.saveModelRole(existingId, draft, expectedHubGen, expectedScope)

    fun deleteAssistantModelRole(
        roleId: String,
        expectedRevision: Long? = null,
        expectedScope: SpatialModelsScopeToken? = null,
        expectedHubGen: Long? = null,
    ) = assistantModelsCoordinator.deleteModelRole(roleId, expectedHubGen, expectedScope, expectedRevision)

    fun probeAssistantReadiness(
        expectedScope: SpatialModelsScopeToken? = null,
        expectedHubGen: Long? = null,
    ) = assistantModelsCoordinator.probeReadiness(expectedHubGen, expectedScope)

    fun setAssistantReadinessDismissed(
        dismissed: Boolean,
        expectedScope: SpatialModelsScopeToken? = null,
        expectedHubGen: Long? = null,
    ) = assistantModelsCoordinator.setReadinessDismissed(dismissed, expectedHubGen, expectedScope)

    fun dismissAssistantModelsFeedback(expectedHubGen: Long? = null) =
        assistantModelsCoordinator.dismissFeedback(expectedHubGen)

    // ---- Wave 44: Native Assistant Governance, Trust Grants, Outbound Messages, Extension Trust & Skills ----

    fun syncAssistantGovernanceScope(expectedHubGen: Long? = null) =
        assistantGovernanceCoordinator.syncScope(expectedHubGen = expectedHubGen)

    fun refreshAssistantGovernance(expectedHubGen: Long? = null) {
        assistantGovernanceCoordinator.refresh(expectedHubGen = expectedHubGen)
        val st = _state.value
        if (st.workspaceMode is WorkspaceMode.Live && !st.hubParity.extensionsAuthoritative) {
            parityCoordinator.refreshHubParity(coalesceIfActive = true)
        }
    }

    fun revokeAssistantAlwaysGrant(
        keyHash: String,
        expectedGrant: persona.core.contracts.api.AlwaysGrant? = null,
        expectedScope: SpatialGovernanceScopeToken? = null,
        expectedHubGen: Long? = null,
    ) = assistantGovernanceCoordinator.revokeAlwaysGrant(
        keyHash = keyHash,
        expectedHubGen = expectedHubGen,
        expectedScope = expectedScope,
        expectedGrant = expectedGrant,
    )

    fun revokeAssistantStandingAuthorization(
        id: String,
        expectedStanding: persona.core.contracts.StandingAuthorization? = null,
        expectedScope: SpatialGovernanceScopeToken? = null,
        expectedHubGen: Long? = null,
    ) = assistantGovernanceCoordinator.revokeStandingAuthorization(
        id = id,
        expectedHubGen = expectedHubGen,
        expectedScope = expectedScope,
        expectedStanding = expectedStanding,
    )

    fun revokeAssistantTaskTrust(
        key: String,
        expectedTaskTrust: persona.core.contracts.api.TaskTrustKind? = null,
        expectedScope: SpatialGovernanceScopeToken? = null,
        expectedHubGen: Long? = null,
    ) = assistantGovernanceCoordinator.revokeTaskTrust(
        key = key,
        expectedHubGen = expectedHubGen,
        expectedScope = expectedScope,
        expectedTaskTrust = expectedTaskTrust,
    )

    fun setAssistantAgentCommunication(
        enabled: Boolean,
        expectedScope: SpatialGovernanceScopeToken? = null,
        expectedHubGen: Long? = null,
    ) = assistantGovernanceCoordinator.setAgentCommunication(enabled, expectedHubGen, expectedScope)

    fun checkAssistantOutboundApprovalStatus(
        expectedScope: SpatialGovernanceScopeToken? = null,
        expectedHubGen: Long? = null,
    ) = assistantGovernanceCoordinator.checkOutboundApprovalStatus(expectedHubGen, expectedScope)

    fun changeAssistantConversationCategory(
        category: String,
        add: Boolean,
        expectedScope: SpatialGovernanceScopeToken? = null,
        expectedHubGen: Long? = null,
    ) = assistantGovernanceCoordinator.changeConversationCategory(category, add, expectedHubGen, expectedScope)

    fun toggleAssistantExtensionCategory(
        extensionId: String,
        category: String,
        grant: Boolean,
        expectedRevision: String? = null,
        expectedOwner: String? = SpatialAssistantGovernanceModel.UNSPECIFIED_TRUST_OWNER,
        expectedScope: SpatialGovernanceScopeToken? = null,
        expectedHubGen: Long? = null,
        expectedInstallFingerprint: SpatialExtensionInstallFingerprint? = null,
    ) = assistantGovernanceCoordinator.toggleExtensionCategory(
        extensionId,
        category,
        grant,
        expectedOwner,
        expectedHubGen,
        expectedScope,
        expectedRevision,
        expectedInstallFingerprint,
    )

    fun setAssistantExtensionTrustLevel(
        extensionId: String,
        trust: String,
        expectedRevision: String? = null,
        expectedOwner: String? = SpatialAssistantGovernanceModel.UNSPECIFIED_TRUST_OWNER,
        expectedScope: SpatialGovernanceScopeToken? = null,
        expectedHubGen: Long? = null,
        expectedInstallFingerprint: SpatialExtensionInstallFingerprint? = null,
    ) = assistantGovernanceCoordinator.setExtensionTrustLevel(
        extensionId = extensionId,
        trust = trust,
        expectedRevision = expectedRevision,
        expectedOwner = expectedOwner,
        expectedHubGen = expectedHubGen,
        expectedScope = expectedScope,
        expectedInstallFingerprint = expectedInstallFingerprint,
    )

    fun saveAssistantExtensionTrust(
        extensionId: String,
        trust: String,
        categories: List<String>,
        expectedRevision: String? = null,
        expectedOwner: String? = SpatialAssistantGovernanceModel.UNSPECIFIED_TRUST_OWNER,
        expectedScope: SpatialGovernanceScopeToken? = null,
        expectedHubGen: Long? = null,
        expectedInstallFingerprint: SpatialExtensionInstallFingerprint? = null,
    ) = assistantGovernanceCoordinator.saveExtensionTrust(
        extensionId = extensionId,
        trust = trust,
        categories = categories,
        expectedRevision = expectedRevision,
        expectedOwner = expectedOwner,
        expectedHubGen = expectedHubGen,
        expectedScope = expectedScope,
        expectedInstallFingerprint = expectedInstallFingerprint,
    )

    fun prepareAssistantOwnerConfirmation(
        extensionId: String,
        configured: Boolean,
        expectedRevision: String? = null,
        expectedOwner: String? = SpatialAssistantGovernanceModel.UNSPECIFIED_TRUST_OWNER,
        expectedScope: SpatialGovernanceScopeToken? = null,
        expectedHubGen: Long? = null,
        expectedInstallFingerprint: SpatialExtensionInstallFingerprint? = null,
    ) = assistantGovernanceCoordinator.prepareOwnerConfirmation(
        extensionId = extensionId,
        configured = configured,
        expectedRevision = expectedRevision,
        expectedOwner = expectedOwner,
        expectedHubGen = expectedHubGen,
        expectedScope = expectedScope,
        expectedInstallFingerprint = expectedInstallFingerprint,
    )

    fun cancelAssistantOwnerConfirmation(expectedHubGen: Long? = null) =
        assistantGovernanceCoordinator.cancelOwnerConfirmation(expectedHubGen)

    fun selectAssistantSkillsFilter(filter: SpatialSkillsFilter, expectedHubGen: Long? = null) =
        assistantGovernanceCoordinator.selectSkillsFilter(filter, expectedHubGen)

    fun setAssistantSkillsQuery(query: String, expectedHubGen: Long? = null) =
        assistantGovernanceCoordinator.setSkillsQuery(query, expectedHubGen)

    fun loadAssistantSkillDetail(
        skillName: String,
        file: String = SpatialAssistantGovernanceModel.SKILL_INSPECT_ENTRY,
        expectedScope: SpatialGovernanceScopeToken? = null,
        expectedMachineId: String? = SpatialAssistantGovernanceModel.UNSPECIFIED_MACHINE_ID,
        expectedHubGen: Long? = null,
    ) = assistantGovernanceCoordinator.loadSkillDetail(skillName, file, expectedHubGen, expectedScope, expectedMachineId)

    fun closeAssistantSkillDetail(
        expectedScope: SpatialGovernanceScopeToken? = null,
        expectedMachineId: String? = SpatialAssistantGovernanceModel.UNSPECIFIED_MACHINE_ID,
        expectedHubGen: Long? = null,
    ) = assistantGovernanceCoordinator.closeSkillDetail(expectedHubGen, expectedScope, expectedMachineId)

    internal suspend fun reconcileAuthoritativeSessionRow(
        hubGen: Long,
        sessionKey: SessionKey,
        expectedManager: String?,
        expectedEffectiveManager: String?,
        expectedDefaultEpoch: Long,
    ): SessionReconcileOutcome = runtime.reconcileAuthoritativeSessionRow(
        hubGen = hubGen,
        sessionKey = sessionKey,
        state = _state,
        expectedManager = expectedManager,
        expectedEffectiveManager = expectedEffectiveManager,
        expectedDefaultEpoch = expectedDefaultEpoch,
        defaultManagerDiscovery = assistantDefaultManagerDiscovery,
        validateManager = true,
    )

    internal suspend fun reconcileClearedSessionRow(
        hubGen: Long,
        sessionKey: SessionKey,
        expectedManager: String?,
        expectedEffectiveManager: String?,
        expectedDefaultEpoch: Long,
        expectedClearedPick: persona.core.contracts.ModelPick?,
    ): SessionReconcileOutcome = runtime.reconcileAuthoritativeSessionRow(
        hubGen = hubGen,
        sessionKey = sessionKey,
        state = _state,
        expectedManager = expectedManager,
        expectedEffectiveManager = expectedEffectiveManager,
        expectedDefaultEpoch = expectedDefaultEpoch,
        defaultManagerDiscovery = assistantDefaultManagerDiscovery,
        validateManager = true,
        expectedClearedPick = expectedClearedPick,
        isClearReconcile = true,
    )

    internal suspend fun reconcileRestoredSessionRow(
        hubGen: Long,
        sessionKey: SessionKey,
        expectedManager: String?,
        expectedEffectiveManager: String?,
        expectedDefaultEpoch: Long,
        expectedSupersededPick: ExpectedSupersededPick?,
    ): SessionReconcileOutcome = runtime.reconcileAuthoritativeSessionRow(
        hubGen = hubGen,
        sessionKey = sessionKey,
        state = _state,
        expectedManager = expectedManager,
        expectedEffectiveManager = expectedEffectiveManager,
        expectedDefaultEpoch = expectedDefaultEpoch,
        defaultManagerDiscovery = assistantDefaultManagerDiscovery,
        validateManager = true,
        expectedSupersededPick = expectedSupersededPick,
    )

    fun dismissAssistantGovernanceFeedback(expectedHubGen: Long? = null) =
        assistantGovernanceCoordinator.dismissFeedback(expectedHubGen)

    fun acknowledgeAssistantAlwaysGrantRestartWarning(
        expectedScope: SpatialGovernanceScopeToken? = null,
        expectedHubGen: Long? = null,
    ) = assistantGovernanceCoordinator.acknowledgeAlwaysGrantRestartWarning(expectedScope, expectedHubGen)

    fun acknowledgeAssistantAlwaysGrantResetWarning(
        keyHash: String? = null,
        expectedScope: SpatialGovernanceScopeToken? = null,
        expectedHubGen: Long? = null,
    ) = assistantGovernanceCoordinator.acknowledgeAlwaysGrantResetWarning(keyHash, expectedScope, expectedHubGen)

    fun retryAssistantAlwaysGrantReset(
        keyHash: String,
        expectedScope: SpatialGovernanceScopeToken? = null,
        expectedHubGen: Long? = null,
    ) = assistantGovernanceCoordinator.retryAlwaysGrantPermissionReset(keyHash, expectedHubGen, expectedScope)

    fun onAssistantGovernanceReopened(expectedHubGen: Long? = null) {
        assistantGovernanceCoordinator.onSectionReopened(expectedHubGen)
        val st = _state.value
        if (st.workspaceMode is WorkspaceMode.Live && !st.hubParity.extensionsAuthoritative) {
            parityCoordinator.refreshHubParity(coalesceIfActive = true)
        }
    }

    fun openQuickSwitcher() {
        var opened = false
        _state.update {
            if (it.quickSwitcherAvailable) {
                opened = true
                it.copy(quickSwitcherOpen = true)
            } else it
        }
        if (opened && _state.value.starredMessages.supported) {
            starredMessagesCoordinator.refreshStarredList()
        }
    }

    fun closeQuickSwitcher() {
        _state.update { if (it.quickSwitcherOpen) it.copy(quickSwitcherOpen = false) else it }
    }

    fun toggleQuickSwitcher() {
        var opened = false
        _state.update {
            if (it.quickSwitcherAvailable) {
                val next = !it.quickSwitcherOpen
                opened = next
                it.copy(quickSwitcherOpen = next)
            } else it
        }
        if (opened && _state.value.starredMessages.supported) {
            starredMessagesCoordinator.refreshStarredList()
        }
    }

    fun focusComputerAgents(machineId: String, expectedHubGen: Long? = null) {
        if (machineId.isNotBlank() && _state.value.settingsOpen) {
            serverSettingsCoordinator.stopActiveUpdateCheck(expectedHubGen = expectedHubGen)
        }
        sessionStreamCoordinator.focusComputerAgents(machineId, expectedHubGen)
    }

    fun restoreSavedWorkspace(
        context: Context?,
        expectedHubGen: Long? = null,
        requireCompanionTarget: Boolean = false,
    ): Boolean = workspaceCoordinator.restoreSavedWorkspace(
        context = context,
        expectedHubGen = expectedHubGen,
        requireCompanionTarget = requireCompanionTarget,
    )

    // ---- Wave 18: Overview Glance v2 Telemetry & Spatial Desk Workspace Presets ----

    internal var machineMetricsApiOverrideForTest: persona.core.contracts.api.MachineMetricsApi?
        get() = machineMetricsCoordinator.metricsApiOverride
        set(value) { machineMetricsCoordinator.metricsApiOverride = value }

    fun loadMachineMetricsHistory(
        machineId: String,
        range: persona.core.contracts.MetricRange,
        expectedHubGen: Long? = null,
        coalesceIfActive: Boolean = false,
    ) = machineMetricsCoordinator.loadMachineHistory(
        machineId = machineId,
        range = range,
        expectedHubGen = expectedHubGen,
        coalesceIfActive = coalesceIfActive,
    )

    fun attachMachineHistoryTrendConsumer(machineId: String): Long =
        machineMetricsCoordinator.attachHistoryTrendConsumer(machineId)

    fun detachMachineHistoryTrendConsumer(machineId: String, consumerId: Long) =
        machineMetricsCoordinator.detachHistoryTrendConsumer(machineId, consumerId)

    fun attachMachinesWorkbench(expectedHubGen: Long? = null): Long? =
        workspaceCoordinator.attachMachinesWorkbench(expectedHubGen = expectedHubGen)

    fun detachMachinesWorkbench(attachmentId: Long) =
        workspaceCoordinator.detachMachinesWorkbench(attachmentId = attachmentId)

    fun applyDeskPreset(
        context: Context?,
        preset: SpatialDeskPresetKind,
        expectedHubGen: Long? = null,
    ): SpatialDeskPresetPlan? = workspaceCoordinator.applyDeskPreset(
        context = context,
        preset = preset,
        expectedHubGen = expectedHubGen,
    )

    fun saveCurrentDeskLayout(
        context: Context?,
        expectedHubGen: Long? = null,
    ): SpatialWorkspaceSnapshot? = workspaceCoordinator.saveCurrentDeskLayout(
        context = context,
        expectedHubGen = expectedHubGen,
    )

    fun clearSavedDeskLayout(
        context: Context?,
        expectedHubGen: Long? = null,
    ) = workspaceCoordinator.clearSavedDeskLayout(
        context = context,
        expectedHubGen = expectedHubGen,
    )

    fun saveCustomDeskPreset(
        context: Context?,
        name: String,
        allowOverwrite: Boolean = false,
        expectedHubGen: Long? = null,
    ): SpatialCustomPresetUpsertResult = workspaceCoordinator.saveCustomDeskPreset(
        context = context,
        rawName = name,
        allowOverwrite = allowOverwrite,
        expectedHubGen = expectedHubGen,
    )

    fun applyCustomDeskPreset(
        context: Context?,
        presetId: String,
        expectedHubGen: Long? = null,
    ): Boolean = workspaceCoordinator.applyCustomDeskPreset(
        context = context,
        presetId = presetId,
        expectedHubGen = expectedHubGen,
    )

    fun deleteCustomDeskPreset(
        context: Context?,
        presetId: String,
        expectedHubGen: Long? = null,
    ): Boolean = workspaceCoordinator.deleteCustomDeskPreset(
        context = context,
        presetId = presetId,
        expectedHubGen = expectedHubGen,
    )

    fun handleBackNavigation(): Boolean {
        val current = _state.value
        if (current.quickSwitcherOpen) {
            closeQuickSwitcher()
            return true
        }
        if (SpatialSwarmBoardModel.isOpenInMainCockpit(current)) {
            closeSwarmBoard()
            return true
        }
        if (current.subwindowMode != SubwindowMode.None) {
            closeSubwindow()
            return true
        }
        if (current.settingsOpen) {
            closeSettings()
            return true
        }
        if (current.activeWebDestination != null) {
            closeWorkbench()
            return true
        }
        return false
    }

    fun selectSettingsSection(section: SettingsSection) {
        _state.update { it.copy(settingsSection = section) }
        if (section != SettingsSection.Connection) {
            serverSettingsCoordinator.stopActiveUpdateCheck()
        }
    }

    fun openManualPairingSettings() {
        sessionStreamCoordinator.bumpTerminalNavigationToken()
        _state.update { it.copy(settingsOpen = true, settingsSection = SettingsSection.Connection, activeWebDestination = null) }
        swarmBoardCoordinator.reconcileVisibility()
    }

    fun updatePairingLinkInput(value: String) {
        synchronized(runtime.hubStorageLock) {
            _state.update { it.copy(pairingLinkInput = value, pairingStatus = PairingStatus.Idle) }
        }
    }

    fun updatePairingTokenInput(value: String) {
        synchronized(runtime.hubStorageLock) {
            _state.update { it.copy(pairingTokenInput = value, pairingStatus = PairingStatus.Idle) }
        }
    }

    fun setLanguageSelection(context: Context, tag: String) {
        SpatialLocale.saveSelection(context, tag)
        val inDemo = synchronized(runtime.hubStorageLock) {
            _state.update { it.copy(selectedLanguageTag = tag) }
            _state.value.workspaceMode == WorkspaceMode.Demo || runtime.activeDemoSessionGens.isNotEmpty()
        }
        if (inDemo) {
            enterDemo(SpatialLocale.wrapContext(context, tag), relocalizingDemo = true)
        }
    }

    fun dismissBannerNotice() {
        synchronized(runtime.hubStorageLock) {
            var clearedReceipt = false
            _state.update { current ->
                val next = current.withShownNoticeDismissed()
                if (current.approvalReceipt != null && next.approvalReceipt == null) {
                    clearedReceipt = true
                }
                next
            }
            if (clearedReceipt) approvalCoordinator.advanceReceiptSeqLocked()
        }
    }

    fun dismissApprovalReceipt() {
        synchronized(runtime.hubStorageLock) {
            approvalCoordinator.advanceReceiptSeqLocked()
            _state.update { it.copy(approvalReceipt = null) }
        }
    }

    // ---- Session Selection, Companion Windows, and Multi-Window Lifecycle ----

    fun selectAssistantSession(sessionKey: SessionKey, expectedHubGen: Long? = null) {
        if (_state.value.settingsOpen) serverSettingsCoordinator.stopActiveUpdateCheck(expectedHubGen = expectedHubGen)
        sessionStreamCoordinator.selectAssistantSession(sessionKey, expectedHubGen)
        val snap = _state.value
        if (snap.activeWebDestination == HubWebDestination.Knowledge &&
            snap.assistantMemory.activeSection != SpatialKnowledgeSection.KnowledgeBase
        ) {
            assistantMemoryCoordinator.refresh(expectedHubGen = expectedHubGen)
        }
    }
    fun openAssistantSearchResult(
        sessionKey: SessionKey,
        title: String,
        updatedAt: String? = null,
        manager: String? = null,
        expectedHubGen: Long? = null,
    ) {
        if (_state.value.settingsOpen) serverSettingsCoordinator.stopActiveUpdateCheck(expectedHubGen = expectedHubGen)
        sessionStreamCoordinator.openAssistantSearchResult(sessionKey, title, updatedAt, manager, expectedHubGen)
    }

    fun openComputerSessions(machineId: String, expectedHubGen: Long? = null) {
        val capturedHubGen: Long
        val hadSubwindow: Boolean
        synchronized(runtime.hubStorageLock) {
            if (expectedHubGen != null && runtime.lifecycleGen != expectedHubGen) return
            // P2-07(R26): Reject stale card navigation targeting a machine that no longer exists in the roster!
            if (machineId !in _state.value.machineById) return
            capturedHubGen = runtime.lifecycleGen
            sessionStreamCoordinator.advanceTerminalNavigationTokenLocked()
            hadSubwindow = _state.value.subwindowMode is SubwindowMode.AgentInspector ||
                _state.value.subwindowMode is SubwindowMode.TerminalPane
            _state.update {
                val layoutChanged = it.primaryDestination != PrimaryDestination.Agents ||
                    it.selectedMachineFilterId != machineId
                it.copy(
                    primaryDestination = PrimaryDestination.Agents,
                    selectedMachineFilterId = machineId,
                    overviewLink = null,
                    activeCustomDeskPresetId = if (layoutChanged) null else it.activeCustomDeskPresetId,
                    settingsOpen = false,
                    activeWebDestination = null,
                    forceWebParity = false,
                )
            }
        }
        if (hadSubwindow && runtime.isCurrentHubGen(capturedHubGen)) {
            closeSubwindow(expectedHubGen = capturedHubGen, restoreReturnDestination = false)
        }
        if (runtime.isCurrentHubGen(capturedHubGen)) {
            serverSettingsCoordinator.stopActiveUpdateCheck(expectedHubGen = capturedHubGen)
            swarmBoardCoordinator.reconcileVisibility()
            connectionCoordinator.resumeDeferredStartupRestoreIfIdle()
        }
    }

    fun selectMachineFilter(machineId: String?, expectedHubGen: Long? = null) {
        val capturedHubGen: Long
        val hadSubwindow: Boolean
        synchronized(runtime.hubStorageLock) {
            if (expectedHubGen != null && runtime.lifecycleGen != expectedHubGen) return
            capturedHubGen = runtime.lifecycleGen
            sessionStreamCoordinator.advanceTerminalNavigationTokenLocked()
            hadSubwindow = _state.value.subwindowMode is SubwindowMode.AgentInspector ||
                _state.value.subwindowMode is SubwindowMode.TerminalPane
            _state.update {
                it.copy(
                    selectedMachineFilterId = machineId,
                    activeWebDestination = it.activeWebDestination?.takeUnless { route -> route == HubWebDestination.Overview },
                    activeCustomDeskPresetId = if (it.selectedMachineFilterId != machineId) null else it.activeCustomDeskPresetId,
                )
            }
        }
        if (hadSubwindow && runtime.isCurrentHubGen(capturedHubGen)) {
            closeSubwindow(expectedHubGen = capturedHubGen, restoreReturnDestination = false)
        }
    }

    fun selectAgentFilter(filter: AgentQuickFilter) {
        _state.update {
            it.copy(
                agentFilter = filter,
                activeCustomDeskPresetId = if (it.agentFilter != filter) null else it.activeCustomDeskPresetId,
            )
        }
    }

    fun updateDraft(sessionKey: SessionKey, draft: String, expectedHubGen: Long? = null) {
        synchronized(runtime.hubStorageLock) {
            if (expectedHubGen != null && runtime.lifecycleGen != expectedHubGen) return
            // Never allow out-of-band manual draft mutations while inline dictation owns this session,
            // ensuring visible composer text and finalized dictated text can never diverge.
            if (_state.value.activeDictationSessionKey == sessionKey) return
            if (_state.value.drafts[sessionKey].orEmpty() == draft) {
                if (draft.isBlank()) {
                    messageSendCoordinator.flushDeferredRestoresLocked(sessionKey)
                }
                return
            }
            messageSendCoordinator.onComposerEditedLocked(sessionKey, draft, bumpComposerGen = false)
            _state.update { current ->
                current.copy(
                    drafts = current.drafts + (sessionKey to draft),
                    composerGenerations = current.composerGenerations + (sessionKey to ((current.composerGenerations[sessionKey] ?: 0L) + 1L)),
                )
            }
            if (draft.isBlank()) {
                messageSendCoordinator.flushDeferredRestoresLocked(sessionKey)
            }
        }
    }

    /**
     * Prepends a redacted Markdown blockquote for [quote] into [sessionKey]'s composer draft (Wave 38).
     * Returns `true` when the quote is staged in the draft, and `false` when fenced by a stale hub
     * generation, active inline dictation, read-only session, or blank quote.
     */
    fun insertQuoteIntoDraft(
        sessionKey: SessionKey,
        quote: SpatialQuotedReply,
        expectedHubGen: Long? = null,
    ): Boolean {
        if (quote.excerpt.isBlank()) return false
        synchronized(runtime.hubStorageLock) {
            if (expectedHubGen != null && runtime.lifecycleGen != expectedHubGen) return false
            if (_state.value.activeDictationSessionKey == sessionKey) return false
            val session = _state.value.sessions.firstOrNull { it.key == sessionKey } ?: return false
            if (!session.canSend) return false
            val existing = _state.value.drafts[sessionKey].orEmpty()
            val composed = SpatialTranscriptActionsModel.composeQuotedDraftText(quote, existing)
            if (composed == existing) return composed.isNotBlank()
            messageSendCoordinator.onComposerEditedLocked(sessionKey, composed, bumpComposerGen = false)
            _state.update { current ->
                current.copy(
                    drafts = current.drafts + (sessionKey to composed),
                    composerGenerations = current.composerGenerations + (sessionKey to ((current.composerGenerations[sessionKey] ?: 0L) + 1L)),
                )
            }
            return true
        }
    }

    fun toggleToolGroupExpanded(groupId: String) {
        _state.update { current ->
            val updated = if (groupId in current.expandedToolGroups) {
                current.expandedToolGroups - groupId
            } else {
                current.expandedToolGroups + groupId
            }
            current.copy(expandedToolGroups = updated)
        }
    }

    fun markPlanReviewed(interactionId: String, expectedHubGen: Long? = null) {
        synchronized(runtime.hubStorageLock) {
            if (expectedHubGen != null && runtime.lifecycleGen != expectedHubGen) return
            _state.update { it.copy(reviewedPlanIds = it.reviewedPlanIds + interactionId) }
        }
    }

    fun openAgentInSubwindow(
        sessionKey: SessionKey,
        tab: SubwindowTab = SubwindowTab.Chat,
        expectedHubGen: Long? = null,
    ) {
        if (_state.value.settingsOpen) serverSettingsCoordinator.stopActiveUpdateCheck(expectedHubGen = expectedHubGen)
        sessionStreamCoordinator.openAgentInSubwindow(sessionKey, tab, expectedHubGen = expectedHubGen)
    }
    fun switchSubwindowTab(tab: SubwindowTab) = sessionStreamCoordinator.switchSubwindowTab(tab)
    fun closeSubwindow(expectedHubGen: Long? = null, restoreReturnDestination: Boolean = true) =
        sessionStreamCoordinator.closeSubwindow(expectedHubGen, restoreReturnDestination)
    internal fun closeNeedsYouReviewer(expectedHubGen: Long) =
        sessionStreamCoordinator.closeSubwindow(expectedHubGen = expectedHubGen, reviewerOnly = true)
    internal fun reviewFromOverview(preview: GlanceReview) =
        sessionStreamCoordinator.reviewNextNeedsYou(expectedPreview = preview)

    fun reviewNextNeedsYou() {
        if (_state.value.settingsOpen) serverSettingsCoordinator.stopActiveUpdateCheck()
        sessionStreamCoordinator.reviewNextNeedsYou()
    }
    fun popOutAgentWindow(
        context: Context,
        sessionKey: SessionKey,
        expectedHubGen: Long? = null,
        expectedLayoutVersion: Long? = null,
    ) = sessionStreamCoordinator.popOutAgentWindow(
        context = context,
        sessionKey = sessionKey,
        expectedHubGen = expectedHubGen,
        expectedLayoutVersion = expectedLayoutVersion,
    )
    fun attachDetachedAgentWindow(
        sessionKey: SessionKey,
        expectedHubGen: Long? = null,
        launchFocusEpoch: Long? = null,
        launchLayoutVersion: Long? = null,
        launchToken: Long? = null,
    ): Long? = sessionStreamCoordinator.attachDetachedAgentWindow(
        sessionKey = sessionKey,
        expectedHubGen = expectedHubGen,
        launchFocusEpoch = launchFocusEpoch,
        launchLayoutVersion = launchLayoutVersion,
        launchToken = launchToken,
    )
    fun detachAgentWindow(
        sessionKey: SessionKey,
        expectedHubGen: Long? = null,
        attachmentId: Long? = null,
        finalContainerDispose: Boolean = false,
    ) = sessionStreamCoordinator.detachAgentWindow(
        sessionKey = sessionKey,
        expectedHubGen = expectedHubGen,
        attachmentId = attachmentId,
        finalContainerDispose = finalContainerDispose,
    )

    fun retireUnattachedAgentLaunch(sessionKey: SessionKey, launchToken: Long) =
        sessionStreamCoordinator.retireUnattachedLaunch(sessionKey, launchToken)

    fun retireUnattachedRemoteScreenLaunch(machineId: String, launchToken: Long) =
        companionWindowsCoordinator.retireUnattachedRemoteScreenLaunch(machineId = machineId, launchToken = launchToken)

    fun openOrRecallOverviewWindow(context: Context) =
        companionWindowsCoordinator.openOrRecallOverviewWindow(context = context)

    fun openRemoteScreenWindow(
        context: Context?,
        machine: Machine,
        expectedHubGen: Long? = null,
        expectedLayoutVersion: Long? = null,
    ) = companionWindowsCoordinator.openRemoteScreenWindow(
        context = context,
        machine = machine,
        expectedHubGen = expectedHubGen,
        expectedLayoutVersion = expectedLayoutVersion,
    )

    fun toggleRemoteScreenViewOnly(machineId: String? = null, expectedHubGen: Long? = null) =
        companionWindowsCoordinator.toggleRemoteScreenViewOnly(machineId = machineId, expectedHubGen = expectedHubGen)

    fun setRemoteScreenPhase(
        machineId: String,
        phase: ScreenPhase,
        expectedHubGen: Long? = null,
        expectedFocusEpoch: Long? = null,
        attachmentId: Long? = null,
        expectedRouteEpoch: Long? = null,
    ) = companionWindowsCoordinator.setRemoteScreenPhase(
        machineId = machineId,
        phase = phase,
        expectedHubGen = expectedHubGen,
        expectedFocusEpoch = expectedFocusEpoch,
        attachmentId = attachmentId,
        expectedRouteEpoch = expectedRouteEpoch,
    )

    fun resetRemoteScreenPhase(
        machineId: String,
        expectedHubGen: Long? = null,
        expectedFocusEpoch: Long? = null,
        attachmentId: Long? = null,
        expectedRouteEpoch: Long? = null,
    ) = companionWindowsCoordinator.resetRemoteScreenPhase(
        machineId = machineId,
        expectedHubGen = expectedHubGen,
        expectedFocusEpoch = expectedFocusEpoch,
        attachmentId = attachmentId,
        expectedRouteEpoch = expectedRouteEpoch,
    )

    fun attachRemoteScreenWindow(
        machineId: String,
        expectedHubGen: Long? = null,
        launchFocusEpoch: Long? = null,
        launchLayoutVersion: Long? = null,
        launchToken: Long? = null,
    ): Long? = companionWindowsCoordinator.attachRemoteScreenWindow(
        machineId = machineId,
        expectedHubGen = expectedHubGen,
        launchFocusEpoch = launchFocusEpoch,
        launchLayoutVersion = launchLayoutVersion,
        launchToken = launchToken,
    )

    fun detachRemoteScreenWindow(
        machineId: String,
        expectedHubGen: Long? = null,
        attachmentId: Long? = null,
        finalContainerDispose: Boolean = false,
    ) = companionWindowsCoordinator.detachRemoteScreenWindow(
        machineId = machineId,
        expectedHubGen = expectedHubGen,
        attachmentId = attachmentId,
        finalContainerDispose = finalContainerDispose,
    )

    fun closeExcludedOverviewWindowIfStale(context: Context) =
        companionWindowsCoordinator.closeExcludedOverviewWindowIfStale(context = context)

    fun closeExcludedDetachedAgentWindowIfStale(
        context: Context,
        sessionKey: SessionKey,
        excludedFocusEpoch: Long?,
    ) = companionWindowsCoordinator.closeExcludedDetachedAgentWindowIfStale(
        context = context,
        sessionKey = sessionKey,
        excludedFocusEpoch = excludedFocusEpoch,
    )

    fun closeExcludedRemoteScreenWindowIfStale(
        context: Context,
        machineId: String,
        excludedFocusEpoch: Long?,
    ) = companionWindowsCoordinator.closeExcludedRemoteScreenWindowIfStale(
        context = context,
        machineId = machineId,
        excludedFocusEpoch = excludedFocusEpoch,
    )

    fun closeRevokedDetachedAgentWindowIfStale(
        context: Context,
        sessionKey: SessionKey,
    ) = companionWindowsCoordinator.closeRevokedDetachedAgentWindowIfStale(
        context = context,
        sessionKey = sessionKey,
    )

    fun closeRevokedRemoteScreenWindowIfStale(
        context: Context,
        machineId: String,
    ) = companionWindowsCoordinator.closeRevokedRemoteScreenWindowIfStale(
        context = context,
        machineId = machineId,
    )

    fun attachOverviewWindow(
        launchFocusEpoch: Long? = null,
        context: Context? = null,
    ): Long? = companionWindowsCoordinator.attachOverviewWindow(
        launchFocusEpoch = launchFocusEpoch,
        context = context,
    )

    fun detachOverviewWindow(attachmentId: Long? = null) =
        companionWindowsCoordinator.detachOverviewWindow(attachmentId = attachmentId)

    fun setOverviewWindowOpen(
        open: Boolean,
        launchFocusEpoch: Long? = null,
        context: Context? = null,
    ): Boolean = companionWindowsCoordinator.setOverviewWindowOpen(
        open = open,
        launchFocusEpoch = launchFocusEpoch,
        context = context,
    )

    fun toggleSidebarCollapsed(context: Context? = null) {
        val nextCollapsed = !_state.value.sidebarCollapsed
        _state.update { it.copy(sidebarCollapsed = nextCollapsed, activeCustomDeskPresetId = null) }
        val app = (context ?: runtime.appContext)?.applicationContext
        if (app != null) {
            SpatialLocale.saveSidebarCollapsed(app, nextCollapsed)
        }
    }

    fun setSpatialAppearance(context: Context, appearance: SpatialAppearance) {
        SpatialLocale.saveAppearanceKey(context.applicationContext, appearance.prefKey)
        _state.update { it.copy(spatialAppearance = appearance) }
    }

    fun setSpatialTypographyScale(context: Context?, scale: SpatialTypographyScale) {
        val app = (context ?: runtime.appContext)?.applicationContext
        if (app != null) {
            SpatialLocale.saveTypographyScaleKey(app, scale.prefKey)
        }
        _state.update { it.copy(spatialTypographyScale = scale) }
    }

    // ---- Voice Dictation & 3D Voice Orb ----

    fun startInlineDictation(
        context: Context,
        sessionKey: SessionKey,
        hostView: View? = null,
        expectedHubGen: Long? = null,
        owner: SpatialDictationOwner = SpatialDictationOwner.Cockpit,
    ): Long = dictationCoordinator.startInlineDictation(context, sessionKey, hostView, expectedHubGen, owner)
    fun stopInlineDictation(
        sendNow: Boolean = false,
        expectedSessionKey: SessionKey? = null,
        expectedHubGen: Long? = null,
        expectedCaptureToken: Long? = null,
        expectedOwner: SpatialDictationOwner? = null,
    ) = dictationCoordinator.stopInlineDictation(
        sendNow = sendNow,
        expectedSessionKey = expectedSessionKey,
        expectedHubGen = expectedHubGen,
        expectedCaptureToken = expectedCaptureToken,
        expectedOwner = expectedOwner,
    )
    fun cancelInlineDictation(
        expectedSessionKey: SessionKey? = null,
        expectedHubGen: Long? = null,
        expectedCaptureToken: Long? = null,
        expectedOwner: SpatialDictationOwner? = null,
    ) = dictationCoordinator.cancelInlineDictation(
        expectedSessionKey = expectedSessionKey,
        expectedHubGen = expectedHubGen,
        expectedCaptureToken = expectedCaptureToken,
        expectedOwner = expectedOwner,
    )
    fun startVoiceListening(context: Context) {
        connectionCoordinator.cancelDeferredColdStartVoice()
        dictationCoordinator.startVoiceListening(context)
    }
    fun stopVoiceListening(autoSend: Boolean = false) {
        connectionCoordinator.cancelDeferredColdStartVoice()
        dictationCoordinator.stopVoiceListening(autoSend)
    }
    fun toggleVoiceListening(context: Context) {
        connectionCoordinator.cancelDeferredColdStartVoice()
        dictationCoordinator.toggleVoiceListening(context)
    }
    fun toggleVoiceListening() {
        connectionCoordinator.cancelDeferredColdStartVoice()
        dictationCoordinator.toggleVoiceListening()
    }
    fun cancelVoiceListening() {
        connectionCoordinator.cancelDeferredColdStartVoice()
        dictationCoordinator.cancelVoiceListening()
    }
    fun clearVoiceTranscript() = dictationCoordinator.clearVoiceTranscript()
    fun requestRecordAudioPermission(context: Context) = dictationCoordinator.requestRecordAudioPermission(context)
    fun onRecordAudioPermissionResult(
        context: Context,
        granted: Boolean,
        requestId: Long? = null,
    ) = dictationCoordinator.onRecordAudioPermissionResult(context, granted, requestId)
    fun onVoicePermissionResult(
        context: Context,
        granted: Boolean,
        requestId: Long? = null,
    ) = dictationCoordinator.onRecordAudioPermissionResult(context, granted, requestId)
    fun sendVoiceTranscript() = dictationCoordinator.sendVoiceTranscript()

    // Check the exact text and recipient shown under the user's gaze. A failed handoff leaves
    // the review intact. Release microphone resources and navigate only after leaving the hub lock.
    internal fun sendReviewedOrbTranscript(review: SpatialOrbPanel) {
        val target = review.recipient ?: return
        val cutoff = synchronized(runtime.hubStorageLock) {
            if (runtime.lifecycleGen != review.hubGeneration || !dictationCoordinator.ownsOrbReviewLocked(review)) return
            val result = messageSendCoordinator.submitMessage(
                target, review.voice.finalTranscript, withComposer = false, expectedHubGen = review.hubGeneration,
            )
            if (result != SubmitResult.Sent) return
            dictationCoordinator.prepareCancelVoiceLocked()
        }
        dictationCoordinator.finalizeCancelVoice(cutoff)
        sessionStreamCoordinator.navigateToAssistantForVoice(review.hubGeneration)
    }

    internal fun stopOrbCapture(token: Long) = dictationCoordinator.stopVoiceListening(expectedOrbToken = token)

    internal fun cancelOrbCapture(token: Long) = dictationCoordinator.cancelOrbVoiceListeningOnly(token)

    internal fun dismissVoiceOrb() {
        connectionCoordinator.cancelDeferredColdStartVoice()
        // Do not cancel an inline microphone or erase a completed transcript when the window goes away.
        val panel = state.value.toSpatialOrbPanel()
        when (panel.phase) {
            OrbPhase.Listening -> stopOrbCapture(panel.voice.captureToken)
            OrbPhase.Access -> cancelOrbCapture(panel.voice.captureToken)
            else -> Unit
        }
    }

    fun interruptVoiceOrAssistant() {
        connectionCoordinator.cancelDeferredColdStartVoice()
        dictationCoordinator.interruptVoiceOrAssistant()
    }
    internal fun dispatchQuickVoicePrompt(prompt: String, panel: SpatialOrbPanel) {
        val target = panel.recipient ?: return
        synchronized(runtime.hubStorageLock) {
            if (!panel.canUsePrompts || runtime.lifecycleGen != panel.hubGeneration ||
                state.value.toSpatialOrbPanel() != panel
            ) return
            val result = messageSendCoordinator.submitMessage(
                target, prompt, withComposer = false, expectedHubGen = panel.hubGeneration,
            )
            if (result != SubmitResult.Sent) return
        }
        sessionStreamCoordinator.navigateToAssistantForVoice(panel.hubGeneration)
    }

    fun dispatchQuickVoicePrompt(context: Context, prompt: String) {
        connectionCoordinator.cancelDeferredColdStartVoice()
        dictationCoordinator.dispatchQuickVoicePrompt(prompt)
    }

    // ---- Messaging, Quick Agent Launch & Interrupt ----

    internal enum class SubmitResult { Sent, NoHub, NothingToSend, PhotosNotReady }

    fun sendMessage(
        sessionKey: SessionKey,
        rawText: String,
        expectedHubGen: Long? = null,
        expectedDictationOwner: SpatialDictationOwner? = null,
        allowedPhotoIds: Set<String>? = null,
        expectedComposerGen: Long? = null,
    ) {
        if (expectedComposerGen != null || allowedPhotoIds != null) {
            val stale = synchronized(runtime.hubStorageLock) {
                if (expectedHubGen != null && runtime.lifecycleGen != expectedHubGen) return
                val ui = _state.value
                val genMismatch = expectedComposerGen != null &&
                    expectedComposerGen != (ui.composerGenerations[sessionKey] ?: 0L)
                val photoMismatch = allowedPhotoIds != null &&
                    ui.pendingPhotos[sessionKey].orEmpty().any { it.id !in allowedPhotoIds }
                genMismatch || photoMismatch
            }
            if (stale) return
        }
        if (dictationCoordinator.interceptActiveInlineSend(sessionKey, expectedHubGen, expectedDictationOwner)) return
        messageSendCoordinator.sendMessage(
            sessionKey = sessionKey,
            rawText = rawText,
            expectedHubGen = expectedHubGen,
            allowedPhotoIds = allowedPhotoIds,
            expectedComposerGen = expectedComposerGen,
        )
    }
    fun sendQuickPrompt(sessionKey: SessionKey, prompt: String, expectedHubGen: Long? = null) =
        messageSendCoordinator.sendQuickPrompt(sessionKey, prompt, expectedHubGen)
    internal fun submitMessage(sessionKey: SessionKey, rawText: String, withComposer: Boolean = true): SubmitResult =
        messageSendCoordinator.submitMessage(sessionKey, rawText, withComposer)
    internal fun sendMessageForTestWithAllowedPhotos(
        sessionKey: SessionKey,
        rawText: String,
        expectedHubGen: Long? = null,
        allowedPhotoIds: Set<String>?,
    ) = messageSendCoordinator.sendMessage(sessionKey, rawText, expectedHubGen, allowedPhotoIds)
    fun dispatchVoicePrompt(prompt: String, expectedHubGen: Long? = null): Boolean =
        messageSendCoordinator.dispatchVoicePrompt(prompt, expectedHubGen)
    suspend fun quickAgentLaunchers(machineId: String): List<AgentLauncher> =
        messageSendCoordinator.quickAgentLaunchers(machineId)
    fun startQuickAgentSession(
        machineId: String? = null,
        agent: String = "claude",
        cwd: String? = null,
        launcherName: String? = null,
        expectedHubGen: Long? = null,
        workspaceId: String? = null,
        host: String? = null,
    ) = messageSendCoordinator.startQuickAgentSession(
        machineId = machineId,
        agent = agent,
        cwd = cwd,
        launcherName = launcherName,
        expectedHubGen = expectedHubGen,
        workspaceId = workspaceId,
        host = host,
    )
    fun interruptSession(sessionKey: SessionKey, expectedHubGen: Long? = null) =
        messageSendCoordinator.interruptSession(sessionKey, expectedHubGen)

    // ---- Native Agent Session Lifecycle Operations (Wave 14) ----

    fun refreshAgentLifecyclePreferences() = agentLifecycleCoordinator.refreshPreferences()
    fun refreshArchivedAgentSessions(machineId: String? = null) =
        agentLifecycleCoordinator.refreshArchivedSessions(machineId)
    fun toggleAgentPin(sessionKey: SessionKey, expectedHubGen: Long? = null) =
        agentLifecycleCoordinator.togglePin(sessionKey, expectedHubGen)
    fun toggleAgentMute(sessionKey: SessionKey, expectedHubGen: Long? = null) =
        agentLifecycleCoordinator.toggleMute(sessionKey, expectedHubGen)
    fun renameAgentSession(sessionKey: SessionKey, title: String, expectedHubGen: Long? = null) =
        agentLifecycleCoordinator.renameAgentSession(sessionKey, title, expectedHubGen)
    fun forkAgentSession(sessionKey: SessionKey, expectedHubGen: Long? = null) =
        agentLifecycleCoordinator.forkAgentSession(sessionKey, expectedHubGen)
    fun closeAgentSession(sessionKey: SessionKey, expectedHubGen: Long? = null) {
        agentLifecycleCoordinator.closeAgentSession(sessionKey, expectedHubGen)
        swarmBoardCoordinator.reconcileVisibility()
    }
    fun deleteAgentSession(sessionKey: SessionKey, expectedHubGen: Long? = null) {
        agentLifecycleCoordinator.deleteAgentSession(sessionKey, expectedHubGen)
        swarmBoardCoordinator.reconcileVisibility()
    }
    fun archiveAgentSession(sessionKey: SessionKey, expectedHubGen: Long? = null) {
        agentLifecycleCoordinator.archiveAgentSession(sessionKey, expectedHubGen)
        swarmBoardCoordinator.reconcileVisibility()
    }
    fun restoreArchivedAgentSession(sessionKey: SessionKey) =
        agentLifecycleCoordinator.restoreArchivedSession(sessionKey)
    fun verifyUncertainAgentSession(sessionKey: SessionKey) =
        agentLifecycleCoordinator.verifyUncertainSession(sessionKey)
    fun dismissAgentLifecycleError(sessionKey: SessionKey? = null) =
        agentLifecycleCoordinator.dismissError(sessionKey)

    // ---- Native Standalone Terminal Panes & Home Shell (Wave 16) ----

    // ---- Native Worktree Manager (Wave 31) ----

    fun refreshMachineWorktrees(machineId: String, expectedHubGen: Long? = null) =
        worktreesCoordinator.refreshMachineWorktrees(machineId, expectedHubGen)

    fun dismissWorktreeMachineFeedback(machineId: String, expectedHubGen: Long? = null) =
        worktreesCoordinator.dismissMachineFeedback(machineId, expectedHubGen)

    fun openCreateWorktree(target: SpatialWorktreeTarget, expectedHubGen: Long? = null) =
        worktreesCoordinator.openCreateWorktree(target, expectedHubGen)

    fun closeCreateWorktree(expectedHubGen: Long? = null) =
        worktreesCoordinator.closeCreateWorktree(expectedHubGen)

    fun prepareCreateWorktree(sourceKey: String, force: Boolean = true, expectedHubGen: Long? = null) =
        worktreesCoordinator.prepareCreateWorktree(sourceKey, force, expectedHubGen)

    fun switchToBasicCreateWorktree(sourceKey: String, expectedHubGen: Long? = null) =
        worktreesCoordinator.switchToBasicCreate(sourceKey, expectedHubGen)

    fun updateCreateWorktreeDraft(
        sourceKey: String,
        expectedHubGen: Long? = null,
        transform: (SpatialWorktreeDraft, persona.core.contracts.api.WorktreePrepare?) -> SpatialWorktreeDraft,
    ) = worktreesCoordinator.updateCreateDraft(sourceKey, expectedHubGen, transform)

    fun searchWorktreeSources(sourceKey: String, query: String, expectedHubGen: Long? = null) =
        worktreesCoordinator.searchWorktreeSources(sourceKey, query, expectedHubGen)

    fun saveWorktreePreset(
        sourceKey: String,
        name: String,
        directories: String,
        expectedHubGen: Long? = null,
    ) = worktreesCoordinator.saveWorktreePreset(sourceKey, name, directories, expectedHubGen)

    fun submitCreateWorktree(sourceKey: String, expectedHubGen: Long? = null) =
        worktreesCoordinator.submitCreateWorktree(sourceKey, expectedHubGen)

    fun resetCreatedWorktree(sourceKey: String, expectedHubGen: Long? = null) =
        worktreesCoordinator.resetCreatedWorktree(sourceKey, expectedHubGen)

    fun openRenameWorktree(target: SpatialWorktreeTarget, expectedHubGen: Long? = null) =
        worktreesCoordinator.openRenameWorktree(target, expectedHubGen)

    fun closeRenameWorktree(expectedHubGen: Long? = null) =
        worktreesCoordinator.closeRenameWorktree(expectedHubGen)

    fun renameWorktree(target: SpatialWorktreeTarget, newName: String, expectedHubGen: Long? = null) =
        worktreesCoordinator.renameWorktree(target, newName, expectedHubGen)

    fun openAndPreviewDeleteWorktree(target: SpatialWorktreeTarget, expectedHubGen: Long? = null) =
        worktreesCoordinator.openAndPreviewDeleteWorktree(target, expectedHubGen)

    fun closeDeleteWorktree(expectedHubGen: Long? = null) =
        worktreesCoordinator.closeDeleteWorktree(expectedHubGen)

    fun confirmDeleteWorktree(
        target: SpatialWorktreeTarget,
        discardChanges: Boolean,
        deleteBranch: Boolean,
        expectedHubGen: Long? = null,
    ) = worktreesCoordinator.confirmDeleteWorktree(target, discardChanges, deleteBranch, expectedHubGen)

    fun reconcileDeleteWorktree(target: SpatialWorktreeTarget, expectedHubGen: Long? = null) =
        worktreesCoordinator.reconcileDeleteWorktree(target, expectedHubGen)

    // ---- Native Machine Management (Wave 45) ----

    internal var machineManagementWireOverrideForTest: SpatialMachineManagementWire?
        get() = machineManagementCoordinator.wireOverride
        set(value) { machineManagementCoordinator.wireOverride = value }

    internal suspend fun awaitMachineManagementJobsForTest() =
        machineManagementCoordinator.awaitActiveJobsForTest()

    fun loadMachineRuntime(
        machineId: String,
        forceRefresh: Boolean = false,
        expectedHubGen: Long? = null,
        expectedManagerOwner: String? = SpatialMachineManagementModel.UNSPECIFIED_MANAGER_OWNER,
    ) = machineManagementCoordinator.loadMachineRuntime(machineId, forceRefresh, expectedHubGen, expectedManagerOwner)

    fun startMachineHerdr(
        machineId: String,
        expectedHubGen: Long? = null,
        expectedManagerOwner: String? = SpatialMachineManagementModel.UNSPECIFIED_MANAGER_OWNER,
    ) = machineManagementCoordinator.startHerdr(machineId, expectedHubGen, expectedManagerOwner)

    fun loadMachineLauncherQuota(
        machineId: String,
        launcherName: String,
        forceRefresh: Boolean = false,
        expectedHubGen: Long? = null,
        expectedManagerOwner: String? = SpatialMachineManagementModel.UNSPECIFIED_MANAGER_OWNER,
    ) = machineManagementCoordinator.loadLauncherQuota(
        machineId = machineId,
        launcherName = launcherName,
        forceRefresh = forceRefresh,
        expectedHubGen = expectedHubGen,
        expectedManagerOwner = expectedManagerOwner,
    )

    fun toggleGatewayQuotas(expectedHubGen: Long? = null) =
        machineManagementCoordinator.toggleGatewayQuotas(expectedHubGen)

    fun refreshGatewayQuotas(forceRefresh: Boolean = true, expectedHubGen: Long? = null) =
        machineManagementCoordinator.refreshGatewayQuotas(forceRefresh, expectedHubGen)

    fun reconnectMachine(
        machineId: String,
        expectedHubGen: Long? = null,
        expectedManagerOwner: String? = SpatialMachineManagementModel.UNSPECIFIED_MANAGER_OWNER,
    ) = machineManagementCoordinator.reconnectMachine(machineId, expectedHubGen, expectedManagerOwner)

    fun deployMachine(
        machineId: String,
        expectedHubGen: Long? = null,
        expectedManagerOwner: String? = SpatialMachineManagementModel.UNSPECIFIED_MANAGER_OWNER,
    ) = machineManagementCoordinator.deployMachine(machineId, expectedHubGen, expectedManagerOwner)

    fun openRenameMachine(
        machineId: String,
        expectedHubGen: Long? = null,
        expectedManagerOwner: String? = SpatialMachineManagementModel.UNSPECIFIED_MANAGER_OWNER,
    ) = machineManagementCoordinator.openRename(machineId, expectedHubGen, expectedManagerOwner)

    fun updateRenameMachineDraft(
        machineId: String,
        draftName: String,
        expectedDraftToken: Long? = null,
        expectedHubGen: Long? = null,
    ) = machineManagementCoordinator.updateRenameDraft(machineId, draftName, expectedDraftToken, expectedHubGen)

    fun closeRenameMachine(
        expectedDraftToken: Long? = null,
        expectedHubGen: Long? = null,
    ) = machineManagementCoordinator.closeRename(expectedDraftToken, expectedHubGen)

    fun submitRenameMachine(
        machineId: String,
        overrideName: String? = null,
        expectedDraftToken: Long? = null,
        expectedHubGen: Long? = null,
    ) = machineManagementCoordinator.submitRename(machineId, overrideName, expectedDraftToken, expectedHubGen)

    fun openRemoveMachineConfirm(
        machineId: String,
        expectedHubGen: Long? = null,
        expectedManagerOwner: String? = SpatialMachineManagementModel.UNSPECIFIED_MANAGER_OWNER,
    ) = machineManagementCoordinator.openRemoveConfirm(machineId, expectedHubGen, expectedManagerOwner)

    fun closeRemoveMachineConfirm(
        expectedConfirmToken: Long? = null,
        expectedHubGen: Long? = null,
    ) = machineManagementCoordinator.closeRemoveConfirm(expectedConfirmToken, expectedHubGen)

    fun confirmRemoveMachine(machineId: String, confirmToken: Long, expectedHubGen: Long? = null) =
        machineManagementCoordinator.confirmRemove(machineId, confirmToken, expectedHubGen)

    fun dismissMachineManagementFeedback(
        machineId: String,
        expectedFeedbackToken: Long? = null,
        expectedHubGen: Long? = null,
    ) = machineManagementCoordinator.dismissMachineFeedback(machineId, expectedFeedbackToken, expectedHubGen)

    fun dismissGlobalMachineManagementFeedback(
        expectedFeedbackToken: Long? = null,
        expectedHubGen: Long? = null,
    ) = machineManagementCoordinator.dismissGlobalFeedback(expectedFeedbackToken, expectedHubGen)

    // ---- Wave 46: Native Computer Pairing & Dev-Server Port Forwarding Preview ----

    fun toggleAddComputerPanel(expectedHubGen: Long? = null) =
        computerPairingCoordinator.toggleAddPanel(expectedHubGen)

    fun openAddComputerPanel(expectedHubGen: Long? = null) =
        computerPairingCoordinator.openAddPanel(expectedHubGen)

    fun openConfirmComputerPanel(machineId: String?, expectedHubGen: Long? = null) =
        computerPairingCoordinator.openConfirmPanel(machineId, expectedHubGen)

    fun closeComputerPairingPanel(expectedHubGen: Long? = null) =
        computerPairingCoordinator.closePanel(expectedHubGen)

    fun setComputerPairingOs(os: persona.core.contracts.api.ComputerOs, expectedHubGen: Long? = null) =
        computerPairingCoordinator.setOs(os, expectedHubGen)

    fun selectComputerPairingManager(managerId: String, expectedHubGen: Long? = null) =
        computerPairingCoordinator.selectManager(managerId, expectedHubGen)

    fun retryLoadComputerPairingRoster(expectedHubGen: Long? = null) =
        computerPairingCoordinator.retryLoadRoster(expectedHubGen)

    fun updateComputerPairingName(rawName: String, expectedHubGen: Long? = null) =
        computerPairingCoordinator.updateNameDraft(rawName, expectedHubGen)

    fun submitAddComputer(expectedSessionToken: Long? = null, expectedHubGen: Long? = null) =
        computerPairingCoordinator.submitAdd(expectedSessionToken, expectedHubGen)

    fun requestNewComputerPairingLink(
        expectedMachineId: String? = null,
        expectedSessionToken: Long? = null,
        expectedHubGen: Long? = null,
        expectedIncarnation: Long? = null,
    ) = computerPairingCoordinator.requestNewLink(
        expectedMachineId = expectedMachineId,
        expectedSessionToken = expectedSessionToken,
        expectedHubGen = expectedHubGen,
        expectedIncarnation = expectedIncarnation,
    )

    fun answerComputerPairing(
        confirm: Boolean,
        expectedMachineId: String? = null,
        expectedSessionToken: Long? = null,
        expectedHubGen: Long? = null,
        expectedIncarnation: Long? = null,
    ) = computerPairingCoordinator.answerPanel(
        confirm = confirm,
        expectedMachineId = expectedMachineId,
        expectedSessionToken = expectedSessionToken,
        expectedHubGen = expectedHubGen,
        expectedIncarnation = expectedIncarnation,
    )

    fun removeBlockingPendingComputer(
        machineId: String,
        expectedSessionToken: Long? = null,
        expectedHubGen: Long? = null,
        expectedIncarnation: Long? = null,
    ) = computerPairingCoordinator.removeBlockingPending(
        machineId = machineId,
        expectedSessionToken = expectedSessionToken,
        expectedHubGen = expectedHubGen,
        expectedIncarnation = expectedIncarnation,
    )

    fun answerInlinePendingComputer(
        machineId: String,
        confirm: Boolean,
        expectedHubGen: Long? = null,
        expectedIncarnation: Long? = null,
    ) = computerPairingCoordinator.answerInlinePending(
        machineId = machineId,
        confirm = confirm,
        expectedHubGen = expectedHubGen,
        expectedIncarnation = expectedIncarnation,
    )

    fun simulateDemoComputerJoined(expectedHubGen: Long? = null) =
        computerPairingCoordinator.simulateDemoComputerJoined(expectedHubGen)

    fun refreshComputerPairingStatus(expectedHubGen: Long? = null) =
        computerPairingCoordinator.refreshStatus(expectedHubGen)

    fun dismissBlockingRemovalFailure(opId: Long, expectedHubGen: Long? = null) =
        computerPairingCoordinator.dismissBlockingRemovalFailure(opId, expectedHubGen)

    fun updateCustomPortDraft(
        machineId: String,
        rawPort: String,
        expectedHubGen: Long? = null,
        expectedConfigEpoch: Long? = null,
    ) =
        portPreviewCoordinator.updateCustomPortDraft(machineId, rawPort, expectedHubGen, expectedConfigEpoch)

    fun updateCustomPathDraft(
        machineId: String,
        rawPath: String,
        expectedHubGen: Long? = null,
        expectedConfigEpoch: Long? = null,
    ) =
        portPreviewCoordinator.updateCustomPathDraft(machineId, rawPath, expectedHubGen, expectedConfigEpoch)

    fun setCustomPortSecure(
        machineId: String,
        secure: Boolean,
        expectedHubGen: Long? = null,
        expectedConfigEpoch: Long? = null,
    ) =
        portPreviewCoordinator.setCustomSecure(machineId, secure, expectedHubGen, expectedConfigEpoch)

    fun probeCustomPort(
        machineId: String,
        expectedHubGen: Long? = null,
        expectedConfigEpoch: Long? = null,
    ) =
        portPreviewCoordinator.probeCustomPort(machineId, expectedHubGen, expectedConfigEpoch)

    fun openCustomPort(
        machineId: String,
        expectedHubGen: Long? = null,
        expectedConfigEpoch: Long? = null,
    ) =
        portPreviewCoordinator.openCustomPort(machineId, expectedHubGen, expectedConfigEpoch)

    fun openPortPreview(
        machineId: String,
        port: Int,
        path: String = "/",
        secure: Boolean = false,
        listed: Boolean = false,
        title: String? = null,
        expectedHubGen: Long? = null,
        expectedConfigEpoch: Long? = null,
    ) = portPreviewCoordinator.openPortPreview(
        machineId = machineId,
        port = port,
        path = path,
        secure = secure,
        listed = listed,
        title = title,
        expectedHubGen = expectedHubGen,
        expectedConfigEpoch = expectedConfigEpoch,
    )

    fun probePort(
        machineId: String,
        port: Int,
        force: Boolean = false,
        recordMachineFeedback: Boolean = false,
        expectedHubGen: Long? = null,
        expectedConfigEpoch: Long? = null,
    ) = portPreviewCoordinator.probePort(
        machineId = machineId,
        port = port,
        force = force,
        recordMachineFeedback = recordMachineFeedback,
        expectedHubGen = expectedHubGen,
        expectedConfigEpoch = expectedConfigEpoch,
    )

    fun reloadActivePortPreview(expectedPreviewToken: Long? = null, expectedHubGen: Long? = null) =
        portPreviewCoordinator.reloadActivePreview(expectedHubGen = expectedHubGen, expectedPreviewToken = expectedPreviewToken)

    fun closeActivePortPreview(expectedPreviewToken: Long? = null, expectedHubGen: Long? = null) =
        portPreviewCoordinator.closeActivePreview(expectedHubGen = expectedHubGen, expectedPreviewToken = expectedPreviewToken)

    fun reportActivePortPreviewWebError(previewToken: Long, detail: String?, expectedHubGen: Long? = null) =
        portPreviewCoordinator.reportActivePreviewWebError(previewToken, detail, expectedHubGen)

    fun reportActivePortPreviewIsolationUnsupported(previewToken: Long, expectedHubGen: Long? = null) =
        portPreviewCoordinator.reportActivePreviewIsolationUnsupported(previewToken, expectedHubGen)

    internal var terminalPanesOverrideForTest: persona.core.contracts.api.TerminalPanes?
        get() = terminalPanesCoordinator.terminalPanesOverride
        set(value) { terminalPanesCoordinator.terminalPanesOverride = value }

    fun refreshMachineTerminalPanes(machineId: String, expectedHubGen: Long? = null) =
        terminalPanesCoordinator.refreshMachinePanes(machineId, expectedHubGen)

    fun openMachineHomeShell(
        machineId: String,
        reuse: Boolean = true,
        hostKind: String? = null,
        expectedHubGen: Long? = null,
    ) = terminalPanesCoordinator.openHomeShell(machineId, reuse = reuse, kind = hostKind, expectedHubGen = expectedHubGen)

    fun openTerminalPaneItem(
        machineId: String,
        pane: persona.core.contracts.api.PaneItem,
        hostKind: String? = null,
        expectedHubGen: Long? = null,
    ) = terminalPanesCoordinator.openPane(machineId, pane, hostKind = hostKind, expectedHubGen = expectedHubGen)

    fun openNewTerminalTab(
        machineId: String,
        workspaceId: String,
        hostKind: String? = null,
        cwd: String? = null,
        expectedHubGen: Long? = null,
    ) = terminalPanesCoordinator.openNewTab(machineId, workspaceId, kind = hostKind, cwd = cwd, expectedHubGen = expectedHubGen)

    fun splitTerminalPane(
        machineId: String,
        pane: String,
        direction: persona.core.contracts.api.PaneSplitDirection,
        hostKind: String? = null,
        expectedHubGen: Long? = null,
    ) = terminalPanesCoordinator.splitPane(machineId, pane, direction, hostKind = hostKind, expectedHubGen = expectedHubGen)

    fun renameTerminalTab(
        machineId: String,
        tabId: String,
        label: String,
        hostKind: String? = null,
        expectedHubGen: Long? = null,
    ) = terminalPanesCoordinator.renameTab(machineId, tabId, label, hostKind = hostKind, expectedHubGen = expectedHubGen)

    fun closeTerminalPane(
        machineId: String,
        pane: String,
        terminalAddress: String? = null,
        hostKind: String? = null,
        expectedHubGen: Long? = null,
    ) = terminalPanesCoordinator.closePane(machineId, pane, terminalAddress = terminalAddress, hostKind = hostKind, expectedHubGen = expectedHubGen)

    fun closeTerminalTab(
        machineId: String,
        tabId: String,
        hostKind: String? = null,
        paneTerminals: List<String> = emptyList(),
        expectedHubGen: Long? = null,
    ) = terminalPanesCoordinator.closeTab(machineId, tabId, hostKind = hostKind, paneTerminalsInTab = paneTerminals, expectedHubGen = expectedHubGen)

    fun previewCloseFinishedPanes(machineId: String, expectedHubGen: Long? = null) =
        terminalPanesCoordinator.previewCloseFinished(machineId, expectedHubGen)

    fun confirmCloseFinishedPanes(machineId: String, paneIds: List<String>, expectedHubGen: Long? = null) =
        terminalPanesCoordinator.confirmCloseFinished(machineId, paneIds, expectedHubGen)

    fun dismissCloseFinishedPreview(machineId: String, expectedHubGen: Long? = null) =
        terminalPanesCoordinator.dismissFinishedPreview(machineId, expectedHubGen)

    fun dismissTerminalPanesError(machineId: String, expectedHubGen: Long? = null) =
        terminalPanesCoordinator.dismissMachineError(machineId, expectedHubGen)

    fun dismissTerminalGitReceipt(machineId: String, expectedHubGen: Long? = null) =
        terminalPanesCoordinator.dismissGitReceipt(machineId, expectedHubGen)

    fun gitTerminalPaneAction(
        machineId: String,
        op: persona.core.contracts.api.PaneGitOp,
        pane: String? = null,
        workspaceId: String? = null,
        hostKind: String? = null,
        expectedBranch: String? = null,
        expectedCwd: String? = null,
        expectedHubGen: Long? = null,
    ) = terminalPanesCoordinator.gitPaneAction(
        machineId = machineId,
        op = op,
        pane = pane,
        workspaceId = workspaceId,
        hostKind = hostKind,
        expectedBranch = expectedBranch,
        expectedCwd = expectedCwd,
        expectedHubGen = expectedHubGen,
    )

    fun runAgentInTerminalPane(
        machineId: String,
        pane: String,
        launcher: String,
        hostKind: String? = null,
        expectedHubGen: Long? = null,
    ) = terminalPanesCoordinator.runAgentInPane(
        machineId = machineId,
        pane = pane,
        launcher = launcher,
        hostKind = hostKind,
        expectedHubGen = expectedHubGen,
    )

    fun updateTerminalFontZoom(key: SessionKey, fontZoom: Float, expectedHubGen: Long? = null) =
        terminalPanesCoordinator.updateTerminalFontZoom(key, fontZoom, expectedHubGen)

    fun toggleTerminalSearch(key: SessionKey, expectedHubGen: Long? = null) =
        terminalPanesCoordinator.toggleTerminalSearch(key, expectedHubGen)

    fun updateTerminalSearchQuery(key: SessionKey, query: String, expectedHubGen: Long? = null) =
        terminalPanesCoordinator.updateTerminalSearchQuery(key, query, expectedHubGen)

    fun stepTerminalSearchMatch(key: SessionKey, delta: Int, expectedHubGen: Long? = null) =
        terminalPanesCoordinator.stepTerminalSearchMatch(key, delta, expectedHubGen)

    // ---- Connection, Pairing, Demo, SSH Tunnel & WebView Auth ----

    fun reconnectHub() = connectionCoordinator.reconnectHub()
    fun onAppForegroundChanged(foreground: Boolean, wake: Boolean) =
        connectionCoordinator.onAppForegroundChanged(foreground, wake)
    fun refreshSystemNetwork(lostNetwork: Network? = null) =
        connectionCoordinator.refreshSystemNetwork(lostNetwork)
    fun setSystemNetworkCallbackRegistered(registered: Boolean) =
        connectionCoordinator.setSystemNetworkCallbackRegistered(registered)
    val isSystemNetworkCallbackRegistered: Boolean
        get() = connectionCoordinator.isSystemNetworkCallbackRegistered
    internal var networkSnapshotProviderForTest: persona.spacepro.platform.SpatialNetworkSnapshotProvider
        get() = connectionCoordinator.networkSnapshotProvider
        set(value) { connectionCoordinator.networkSnapshotProvider = value }
    internal var networkRefreshDispatcherForTest: CoroutineDispatcher
        get() = connectionCoordinator.networkRefreshDispatcher
        set(value) { connectionCoordinator.networkRefreshDispatcher = value }
    internal var networkUpdateSinkForTest: ((persona.core.hub.HubNetwork) -> Unit)?
        get() = connectionCoordinator.networkUpdateSinkForTest
        set(value) { connectionCoordinator.networkUpdateSinkForTest = value }
    internal var foregroundUpdateSinkForTest: ((Boolean, Boolean) -> Unit)?
        get() = connectionCoordinator.foregroundUpdateSinkForTest
        set(value) { connectionCoordinator.foregroundUpdateSinkForTest = value }
    internal var activeConnectionIdentityOverrideForTest: (() -> Any?)?
        get() = connectionCoordinator.activeConnectionIdentityOverrideForTest
        set(value) { connectionCoordinator.activeConnectionIdentityOverrideForTest = value }
    internal fun lastKnownNetworkForTest(): persona.core.hub.HubNetwork =
        connectionCoordinator.lastKnownNetworkForTest()
    internal fun lastKnownForegroundForTest(): Boolean =
        connectionCoordinator.lastKnownForegroundForTest()
    internal fun networkRefreshJobForTest(): kotlinx.coroutines.Job? =
        connectionCoordinator.networkRefreshJobForTest()
    internal fun advanceNetworkRefreshSeqForTest(): Long =
        connectionCoordinator.advanceNetworkRefreshSeqForTest()
    internal fun advanceLifecycleGenForTest(): Long =
        connectionCoordinator.advanceLifecycleGenForTest()
    fun refreshLiveSnapshot() = connectionCoordinator.requestLiveSnapshotRefresh()
    fun probeLocalMacHub(endpoint: String = DEFAULT_LOCAL_HUB_URL) = connectionCoordinator.probeLocalMacHub(endpoint)
    fun connectDetectedLocalHub(context: Context) = connectionCoordinator.connectDetectedLocalHub(context)
    internal fun pairFromPrivateHandoff(context: Context, link: String) =
        connectionCoordinator.pairFromPrivateHandoff(context, link)
    fun startPasswordLogin(context: Context, hubAddress: String) =
        connectionCoordinator.startPasswordLogin(context, hubAddress)
    fun enterDemo(context: Context, relocalizingDemo: Boolean = false) =
        connectionCoordinator.enterDemo(context, relocalizingDemo = relocalizingDemo)
    fun exitDemo() = connectionCoordinator.exitDemo()
    fun onQrPairingScanned(context: Context, scannedText: String) =
        connectionCoordinator.onQrPairingScanned(context, scannedText)
    internal fun queueReplacementIfPaired(parsed: ParsedPairingInput, hasStoredHub: Boolean): Boolean =
        connectionCoordinator.queueReplacementIfPaired(parsed, hasStoredHub)
    fun confirmPendingPairLink(
        context: Context,
        expectedPromptEpoch: Long? = null,
        expectedDestructiveReset: Boolean = false,
    ) = connectionCoordinator.confirmPendingPairLink(context, expectedPromptEpoch, expectedDestructiveReset)
    fun dismissPendingPairLink(expectedPromptEpoch: Long? = null) =
        connectionCoordinator.dismissPendingPairLink(expectedPromptEpoch = expectedPromptEpoch)
    fun pairFromInputs(
        context: Context,
        rawLink: String = _state.value.pairingLinkInput,
        manualToken: String = _state.value.pairingTokenInput,
    ) = connectionCoordinator.pairFromInputs(context, rawLink, manualToken)
    fun disconnectHub(context: Context) = connectionCoordinator.disconnectHub(context)
    suspend fun prepareWebViewSession(
        hubUrl: String,
        fallbackToken: String,
        forceRefresh: Boolean = false,
    ): HubWebViewAuth.WebViewAuthSession? =
        connectionCoordinator.prepareWebViewSession(hubUrl, fallbackToken, forceRefresh)
    suspend fun signHubResourceUrl(target: String, fresh: Boolean = false): String? =
        connectionCoordinator.signHubResourceUrl(target, fresh)

    fun loadSshKey() { scope.launch { sshTunnel.loadKey() } }
    fun editSshTunnel(
        host: String? = null,
        port: String? = null,
        user: String? = null,
        targetHost: String? = null,
        targetPort: String? = null,
    ) = sshTunnel.edit(host, port, user, targetHost, targetPort)
    fun setSshAlways(on: Boolean) { scope.launch { val _ = sshTunnel.setAlways(on) } }
    fun testAndSaveSshTunnel(trust: SshHostKey? = null) { scope.launch { val _ = sshTunnel.testAndSave(trust) } }
    fun dismissSshQuestion() = sshTunnel.dismissQuestion()
    fun deleteSshTunnel() { scope.launch { val _ = sshTunnel.delete() } }

    // ---- Photos, Approvals, Reviews, Terminals & Session Streaming ----

    fun attachPhoto(
        context: Context,
        sessionKey: SessionKey,
        expectedHubGen: Long? = null,
        expectedDictationOwner: SpatialDictationOwner? = null,
    ) = photoCoordinator.attachPhoto(context, sessionKey, expectedHubGen, expectedDictationOwner)
    internal fun beginPhotoCapture(
        sessionKey: SessionKey,
        expectedHubGen: Long? = null,
        expectedDictationOwner: SpatialDictationOwner? = null,
    ): String? = photoCoordinator.beginPhotoCapture(sessionKey, expectedHubGen, expectedDictationOwner)
    fun onPhotoCaptured(sessionKey: SessionKey, photoId: String, file: File) =
        photoCoordinator.onPhotoCaptured(sessionKey, photoId, file)
    internal suspend fun uploadStagedPhoto(sessionKey: SessionKey, photoId: String, staged: File) =
        photoCoordinator.uploadStagedPhoto(sessionKey, photoId, staged)
    fun onPhotoCaptureFailed(sessionKey: SessionKey, photoId: String, reason: PhotoFailure) =
        photoCoordinator.onPhotoCaptureFailed(sessionKey, photoId, reason)
    fun removePendingPhoto(
        sessionKey: SessionKey,
        photoId: String,
        expectedHubGen: Long? = null,
        expectedDictationOwner: SpatialDictationOwner? = null,
    ) = photoCoordinator.removePendingPhoto(sessionKey, photoId, expectedHubGen, expectedDictationOwner)
    fun retryPendingPhoto(
        context: Context,
        sessionKey: SessionKey,
        photoId: String,
        expectedHubGen: Long? = null,
        expectedDictationOwner: SpatialDictationOwner? = null,
    ) = photoCoordinator.retryPendingPhoto(context, sessionKey, photoId, expectedHubGen, expectedDictationOwner)
    internal fun sweepPhotoCaptures(
        directory: File,
        sweptBefore: Long = System.currentTimeMillis() - SpatialPhotoCoordinator.CAPTURE_SWEEP_GRACE_MILLIS,
    ) = photoCoordinator.sweepPhotoCaptures(directory, sweptBefore)

    fun toggleSessionReviewPicker(sessionKey: SessionKey, expectedHubGen: Long? = null) =
        approvalCoordinator.toggleSessionReviewPicker(sessionKey, expectedHubGen)
    fun openSessionReviewPicker(sessionKey: SessionKey, expectedHubGen: Long? = null) =
        approvalCoordinator.openSessionReviewPicker(sessionKey, expectedHubGen)
    fun closeSessionReviewPicker(sessionKey: SessionKey, expectedHubGen: Long? = null) =
        approvalCoordinator.closeSessionReviewPicker(sessionKey, expectedHubGen)
    fun refreshSessionReview(sessionKey: SessionKey, expectedHubGen: Long? = null) =
        approvalCoordinator.refreshSessionReview(sessionKey, expectedHubGen)
    fun startSessionReview(
        sessionKey: SessionKey,
        request: SessionReviewRequest = SessionReviewRequest(),
        expectedHubGen: Long? = null,
    ) = approvalCoordinator.startSessionReview(sessionKey, request, expectedHubGen)
    fun resolveInteraction(
        interaction: Interaction,
        action: AnswerAction,
        draft: AnswerDraft = AnswerDraft(),
        expectedHubGen: Long? = null,
    ) = approvalCoordinator.resolveInteraction(interaction, action, draft, expectedHubGen)

    fun sendTerminalKeys(
        sessionKey: SessionKey,
        keys: List<String>,
        text: String = "",
        expectedHubGen: Long? = null,
    ): Boolean = terminalCoordinator.sendTerminalKeys(sessionKey, keys, text, expectedHubGen)
    fun takeOverTerminal(sessionKey: SessionKey, expectedHubGen: Long? = null): Boolean =
        terminalCoordinator.takeOverTerminal(sessionKey, expectedHubGen)
    fun setTerminalViewport(
        sessionKey: SessionKey,
        role: TerminalPanelRole,
        size: TerminalSize,
        expectedHubGen: Long? = null,
    ) = terminalCoordinator.setTerminalViewport(sessionKey, role, size, expectedHubGen)
    fun releaseTerminalViewport(
        sessionKey: SessionKey,
        role: TerminalPanelRole,
        expectedHubGen: Long? = null,
    ) = terminalCoordinator.releaseTerminalViewport(sessionKey, role, expectedHubGen)
    internal fun applyTerminalEvent(event: TerminalEvent, expectedHubGen: Long? = null) =
        terminalCoordinator.applyTerminalEvent(event, expectedHubGen)
    internal fun applyTerminalControlEvent(event: TerminalControlEvent, expectedHubGen: Long? = null) =
        terminalCoordinator.applyTerminalControlEvent(event, expectedHubGen)
    internal fun onTerminalSocketReconnectForTest(preserveSocketGen: Long? = null) {
        val hubGen = synchronized(runtime.hubStorageLock) { runtime.lifecycleGen }
        terminalCoordinator.onSocketReconnectReset(hubGen, preserveSocketGen = preserveSocketGen)
    }
    internal fun simulateEventStreamHelloForTest(socketGen: Long?) {
        terminalCoordinator.setEventStreamSocketGenForTest(socketGen)
    }
    internal fun simulateEventStreamPongForTest(pongId: String?) {
        terminalCoordinator.onEventStreamPong(pongId)
    }
    internal fun resubscribeTerminalForTest(sessionKey: SessionKey, isReconnect: Boolean): Boolean {
        if (!isReconnect && terminalCoordinator.isSubscribedOnCurrentSocket(sessionKey)) return true
        val (hubGen, terminal) = synchronized(runtime.hubStorageLock) {
            runtime.lifecycleGen to (runtime.activeTerminalTransport ?: return false)
        }
        return sessionStreamCoordinator.subscribeTerminalIfStillTracked(
            hubGen = hubGen,
            connection = null,
            terminalTransport = terminal,
            sessionKey = sessionKey,
            isReconnect = isReconnect,
        )
    }

    fun loadSessionItems(sessionKey: SessionKey) = sessionStreamCoordinator.loadSessionItems(sessionKey)
    fun retrySessionItems(sessionKey: SessionKey, expectedHubGen: Long? = null) =
        sessionStreamCoordinator.retrySessionItems(sessionKey, expectedHubGen)
    fun loadOlderSessionItems(sessionKey: SessionKey, expectedHubGen: Long? = null) =
        sessionStreamCoordinator.loadOlderSessionItems(sessionKey, expectedHubGen)
    fun expandFullItem(sessionKey: SessionKey, itemId: String, expectedHubGen: Long? = null) =
        sessionStreamCoordinator.expandFullItem(sessionKey, itemId, expectedHubGen)
    internal suspend fun loadWorkPage(sessionKey: SessionKey, request: SpatialWorkRead, expectedHubGen: Long) =
        readSpatialWorkPage(runtime, state, sessionKey, request, expectedHubGen)
    internal fun buildSessionSubscribePayload(sessionKey: SessionKey): JsonObject =
        sessionStreamCoordinator.buildSessionSubscribePayload(sessionKey)

    fun handleIncomingCommand(context: Context, command: PicoOsHooks.ResolvedIntentCommand) {
        when (command) {
            PicoOsHooks.ResolvedIntentCommand.OpenAssistant -> {
                if (_state.value.preferMacDesktopWebShell) navigateDesktopWebRoute("/")
                else selectPrimaryDestination(PrimaryDestination.Assistant)
            }
            PicoOsHooks.ResolvedIntentCommand.OpenAgents -> {
                if (_state.value.preferMacDesktopWebShell) navigateDesktopWebRoute("/agents")
                else selectPrimaryDestination(PrimaryDestination.Agents)
            }
            PicoOsHooks.ResolvedIntentCommand.ReviewNeedsYou -> {
                if (_state.value.preferMacDesktopWebShell) navigateDesktopWebRoute("/todos")
                else reviewNextNeedsYou()
            }
            PicoOsHooks.ResolvedIntentCommand.StartQrPairing -> QrPairingScanActivity.launch(context)
            PicoOsHooks.ResolvedIntentCommand.StartVoiceInput -> {
                PicoOsHooks.openVoiceOrbWindow(context)
                if (!connectionCoordinator.deferColdStartVoiceIfRestoring(context) { resumeCtx, canStartLocked ->
                        dictationCoordinator.startVoiceListening(resumeCtx, canStartLocked = canStartLocked)
                    }
                ) {
                    startVoiceListening(context)
                }
            }
            PicoOsHooks.ResolvedIntentCommand.EnterDemo -> {
                if (_state.value.preferMacDesktopWebShell) navigateDesktopWebRoute("/")
                enterDemo(context)
            }
            is PicoOsHooks.ResolvedIntentCommand.PairLink -> onQrPairingScanned(context, command.link)
            is PicoOsHooks.ResolvedIntentCommand.OpenAgentWindow -> {
                val target = DemoWindowTargets.resolveAgentSession(
                    state = _state.value,
                    requestedMachineId = command.machineId,
                    requestedSessionId = command.sessionId,
                )
                if (target != null) popOutAgentWindow(context, target)
            }
            is PicoOsHooks.ResolvedIntentCommand.OpenRemoteScreen -> {
                companionWindowsCoordinator.handleOpenRemoteScreenIntent(context, command.machineId)
            }
        }
    }

    // ---- JVM Test Hooks ----

    internal fun installLiveTransportsForTest(
        hubScope: HubScope,
        transport: MessageTransport,
        composer: ChatComposerService?,
        workspaceMode: WorkspaceMode = WorkspaceMode.Live("https://hub.example.com", hubScope.hubId, ConnectionState.Online),
        imageLimits: ImageLimitsTable = ImageLimitsTable.Standard,
        sessions: List<Session> = emptyList(),
        chatTransport: ChatTransport? = null,
        inboxTransport: InboxAssistantTransport? = null,
        tasksApi: TasksApi? = null,
        hubParity: HubParitySnapshot? = null,
        terminalTransport: TerminalTransport? = null,
        hubUrl: String? = null,
        candidates: List<String> = emptyList(),
        token: String? = null,
        fingerprint: String? = null,
    ) {
        val switchedHubScope: Boolean
        synchronized(runtime.hubStorageLock) {
            switchedHubScope = runtime.activeHubScope != null && runtime.activeHubScope != hubScope
            runtime.activeHubScope = hubScope
            if (hubUrl != null) runtime.activeHubUrl = hubUrl
            if (candidates.isNotEmpty()) runtime.activeCandidates = candidates
            if (token != null) runtime.activeToken = token
            if (fingerprint != null) runtime.activeFingerprint = fingerprint
            runtime.activeMessageTransport = transport
            runtime.activeComposerService = composer
            if (terminalTransport != null) {
                runtime.activeTerminalTransport = terminalTransport
            }
            if (chatTransport != null) runtime.activeChatTransport = chatTransport
            if (inboxTransport != null) runtime.activeInboxTransport = inboxTransport
            if (tasksApi != null) runtime.activeTasksApi = tasksApi
            runtime.activeImageLimits = { imageLimits }
            sessionStreamCoordinator.clearAutoRetryLocked()
            approvalCoordinator.clearResolvingCountsLocked()
            messageSendCoordinator.clearDeferredRestoresLocked()
            synchronized(runtime.terminalGridsLock) { messageSendCoordinator.clearRetryOpIdsLocked() }
        }
        _state.update { current ->
            current.copy(
                workspaceMode = workspaceMode,
                sessions = sessions,
                drafts = if (switchedHubScope) emptyMap() else current.drafts,
                composerGenerations = if (switchedHubScope) emptyMap() else current.composerGenerations,
                pendingPhotos = if (switchedHubScope) emptyMap() else current.pendingPhotos,
                sendingPhotos = if (switchedHubScope) emptyMap() else current.sendingPhotos,
                optimisticMessages = if (switchedHubScope) emptyMap() else current.optimisticMessages,
                resolvingInteractionIds = emptySet(),
                interactionAckResetGenerations = emptyMap(),
                hubParity = hubParity ?: current.hubParity,
            )
        }
    }

    internal fun activeItemsAutoRetryCountForTest(): Int = sessionStreamCoordinator.activeItemsAutoRetryCountForTest()
    internal fun retryOpIdCountForTest(): Int = messageSendCoordinator.retryOpIdCountForTest()
    internal fun activeTerminalSessionsSnapshot(): Set<SessionKey> = sessionStreamCoordinator.activeTerminalSessionsSnapshot()
    internal fun subscribedSessionsSnapshot(): Set<SessionKey> = sessionStreamCoordinator.subscribedSessionsSnapshot()
    internal fun currentLifecycleGenForTest(): Long = synchronized(runtime.hubStorageLock) { runtime.lifecycleGen }

    internal var beforeServerUpdateStartDispatchForTest: (() -> Unit)?
        get() = serverSettingsCoordinator.beforeStartDispatchHookForTest
        set(value) {
            serverSettingsCoordinator.beforeStartDispatchHookForTest = value
        }

    internal var beforeServerUpdateCancelDispatchForTest: (() -> Unit)?
        get() = serverSettingsCoordinator.beforeCancelDispatchHookForTest
        set(value) {
            serverSettingsCoordinator.beforeCancelDispatchHookForTest = value
        }

    internal var beforeServerUpdateAutoDispatchForTest: (() -> Unit)?
        get() = serverSettingsCoordinator.beforeAutoDispatchHookForTest
        set(value) {
            serverSettingsCoordinator.beforeAutoDispatchHookForTest = value
        }

    internal var savePartialNotificationPrefsOverrideForTest: (suspend (input: Boolean?, done: persona.core.contracts.api.DoneNotification?) -> persona.core.contracts.api.DeviceNotificationPreferences)?
        get() = serverSettingsCoordinator.partialDevicePrefsSaveOverride
        set(value) {
            serverSettingsCoordinator.partialDevicePrefsSaveOverride = value
        }

    internal var beforeServerUpdateRefreshCommitLockForTest: (() -> Unit)?
        get() = serverSettingsCoordinator.beforeRefreshCommitLockHookForTest
        set(value) {
            serverSettingsCoordinator.beforeRefreshCommitLockHookForTest = value
        }

    internal var updatesRouteCurrentOverrideForTest: (() -> Boolean)?
        get() = serverSettingsCoordinator.updatesRouteCurrentOverrideForTest
        set(value) {
            serverSettingsCoordinator.updatesRouteCurrentOverrideForTest = value
        }

    internal fun simulateServerSettingsRouteChangeForTest(hubGen: Long) {
        synchronized(runtime.hubStorageLock) {
            serverSettingsCoordinator.onHubRouteChangedLocked(hubGen)
        }
    }

    internal fun teardownActiveHubForTest(preserveFocusEpochs: Boolean = false) {
        val prev = synchronized(runtime.hubStorageLock) {
            connectionCoordinator.teardownActiveHubLocked(preserveFocusEpochs = preserveFocusEpochs)
        }
        dictationCoordinator.finalizeCancelVoice(prev.voiceCutoffToken)
        prev.demoHub?.close()
        prev.liveConnection?.close()
        portPreviewCoordinator.closeAsync(prev.portOpener)
    }

    internal fun simulateDemoRelocalizationStateRestoreForTest(
        machines: List<Machine>,
        sessions: List<Session>,
    ) {
        synchronized(runtime.hubStorageLock) {
            val onlineIds = machines.asSequence().filter { it.online }.map { it.id }.toHashSet()
            val restoredActiveScreen = runtime.restoreActiveRemoteScreenAfterRelocalizationLocked(onlineIds)
            _state.update { current ->
                current.copy(
                    workspaceMode = WorkspaceMode.Demo,
                    machines = machines,
                    sessions = sessions,
                    activeRemoteScreenMachineId = restoredActiveScreen,
                )
            }
        }
    }

    internal fun trackedSubscribedSessionsForTest(): Set<SessionKey> =
        sessionStreamCoordinator.trackedSubscribedSessionsSnapshotForTest()

    internal fun trackedActiveTerminalsForTest(): Set<SessionKey> =
        sessionStreamCoordinator.trackedTerminalsSnapshot().toSet()

    internal fun seedTestStateForTest(
        state: SpatialUiState,
        subscribed: Set<SessionKey> = emptySet(),
        activeTerminals: Set<SessionKey> = emptySet(),
    ) {
        synchronized(runtime.hubStorageLock) {
            _state.value = state
            synchronized(runtime.terminalGridsLock) {
                sessionStreamCoordinator.seedTrackingForTestLocked(subscribed, activeTerminals)
            }
        }
    }

    internal fun simulateInlineDictationForTest(
        sessionKey: SessionKey,
        baseDraft: String,
        voice: VoiceOrbState,
        expectedHubGen: Long? = null,
        owner: SpatialDictationOwner = SpatialDictationOwner.Cockpit,
    ) = dictationCoordinator.simulateInlineDictationForTest(sessionKey, baseDraft, voice, expectedHubGen, owner)

    internal fun simulateOrbDictationForTest(
        voice: VoiceOrbState,
        expectedHubGen: Long? = null,
    ) = dictationCoordinator.simulateOrbDictationForTest(voice, expectedHubGen)

    internal fun emitVoiceStateForTest(voice: VoiceOrbState) = dictationCoordinator.emitVoiceStateForTest(voice)

    internal fun applyInteractionResolvedForTest(interactionId: String) =
        sessionStreamCoordinator.updatePendingInteraction(interactionId = interactionId)

    internal fun applyServerEventForTest(
        event: ServerEvent,
        expectedHubGen: Long? = null,
        liveConnectionOverride: persona.core.hub.OkHttpHubConnection? = null,
    ) = sessionStreamCoordinator.applyServerEventForTest(
        event = event,
        expectedHubGen = expectedHubGen,
        liveConnectionOverride = liveConnectionOverride,
    )

    internal fun activeMachineHistoryJobForTest(machineId: String): kotlinx.coroutines.Job? =
        machineMetricsCoordinator.activeHistoryJobForTest(machineId)

    internal fun activeDashboardOwnersCountForTest(): Int =
        machineMetricsCoordinator.activeDashboardOwnersCountForTest()

    internal fun activeParitySyncJobForTest(): kotlinx.coroutines.Job? =
        parityCoordinator.activeParitySyncJobForTest()

    internal fun parityCoordinatorForTest(): SpatialParityCoordinator = parityCoordinator

    internal fun machineManagementCoordinatorForTest(): SpatialMachineManagementCoordinator =
        machineManagementCoordinator

    internal fun computerPairingCoordinatorForTest(): SpatialComputerPairingCoordinator =
        computerPairingCoordinator

    internal fun portPreviewCoordinatorForTest(): SpatialPortPreviewCoordinator =
        portPreviewCoordinator

    internal fun messageSendCoordinatorForTest(): SpatialMessageSendCoordinator =
        messageSendCoordinator

    internal fun photoCoordinatorForTest(): SpatialPhotoCoordinator =
        photoCoordinator

    internal fun companionWindowsCoordinatorForTest(): SpatialCompanionWindowsCoordinator =
        companionWindowsCoordinator

    internal fun eventDispatcherForTest(): SpatialServerEventDispatcher =
        sessionStreamCoordinator.eventDispatcher

    internal fun startDashboardMetricsOrderSeqForTest(): Long = synchronized(runtime.hubStorageLock) {
        machineMetricsCoordinator.nextTelemetryOrderSeqLocked()
    }

    internal fun recordCanceledDashboardFetchForTest(
        fullMetrics: Map<String, persona.core.contracts.MachineMetrics>,
    ) {
        synchronized(runtime.hubStorageLock) {
            val _ = parityCoordinator.classifyAndRecordDashboardFetchLocked(runtime.lifecycleGen, fullMetrics)
        }
    }

    internal fun currentMachinesEventSeqForTest(): Long = synchronized(runtime.hubStorageLock) {
        runtime.machinesEventSeq
    }

    internal fun currentMachinesRosterAuthoritySeqForTest(): Long = synchronized(runtime.hubStorageLock) {
        runtime.machinesRosterAuthoritySeq
    }

    internal fun applyDashboardMetricsForTest(
        fullMetrics: Map<String, persona.core.contracts.MachineMetrics>?,
        dashboardOrderSeq: Long? = null,
        metricsUnsupported: Boolean = false,
    ) {
        synchronized(runtime.hubStorageLock) {
            val orderSeq = dashboardOrderSeq ?: machineMetricsCoordinator.nextTelemetryOrderSeqLocked()
            parityCoordinator.applyParityResultLocked(
                hubGen = runtime.lifecycleGen,
                dashboardOrderSeq = orderSeq,
                fullMetrics = fullMetrics,
                metricsUnsupported = metricsUnsupported,
            )
        }
    }

    internal fun reconcileLiveSnapshotForTest(
        machines: List<Machine>? = null,
        sessions: List<Session>? = null,
        interactions: List<Interaction>? = null,
        mainAssistantId: String? = null,
        startMachinesEventSeq: Long? = null,
        startRosterAuthoritySeq: Long? = null,
        expectedSnapshotSeq: Long? = null,
        sourceSocketGen: Long? = null,
    ) {
        val (hubGen, confirmedRemovals, promotedTerminals) = synchronized(runtime.hubStorageLock) {
            val authoritativeMachines = connectionCoordinator.acceptSnapshotMachinesLocked(
                machines = machines,
                startMachinesEventSeq = startMachinesEventSeq,
                startRosterAuthoritySeq = startRosterAuthoritySeq,
            )
            val res = connectionCoordinator.reconcileLiveSnapshotLocked(
                machines = authoritativeMachines,
                sessions = sessions,
                interactions = interactions,
                mainAssistantId = mainAssistantId,
                expectedSnapshotSeq = expectedSnapshotSeq,
                sourceSocketGen = sourceSocketGen,
                snapshotStartRosterSeq = startRosterAuthoritySeq,
            )
            if (!res.applied) return
            Triple(runtime.lifecycleGen, res.confirmedRemovalKeys, res.promotedTerminalKeys)
        }
        confirmedRemovals.forEach { key ->
            sessionStreamCoordinator.closeSubwindowIfInspecting(hubGen, key)
        }
        if (runtime.isCurrentHubGen(hubGen)) {
            promotedTerminals.forEach { key ->
                terminalCoordinator.ensureTerminalPreview(
                    sessionKey = key,
                    expectedHubGen = hubGen,
                    requireMountedConsumer = true,
                )
            }
        }
    }

    internal fun reconcileMachineSessionsForTest(machineId: String, sessions: List<Session>) {
        val (hubGen, confirmedRemovals, promotedTerminals) = synchronized(runtime.hubStorageLock) {
            val previousSessions = _state.value.sessions
            runtime.recordSessionsEventLocked(machineId, sessions)
            agentModesCoordinator.reconcileSessionsLocked(sessions, complete = false, machineId = machineId)
            val removals = agentLifecycleCoordinator.reconcileSessionsLocked(sessions, complete = false, machineId = machineId)
            removals.forEach { runtime.searchOpenedSessions.remove(it) }
            _state.update { current ->
                current.copy(sessions = runtime.mergeMachineSessionsEventLocked(current.sessions, machineId, sessions))
            }
            val promoted = sessionStreamCoordinator.findPromotedStubTerminalsLocked(previousSessions)
            Triple(runtime.lifecycleGen, removals, promoted)
        }
        confirmedRemovals.forEach { key ->
            sessionStreamCoordinator.closeSubwindowIfInspecting(hubGen, key)
        }
        if (runtime.isCurrentHubGen(hubGen)) {
            promotedTerminals.forEach { key ->
                terminalCoordinator.ensureTerminalPreview(
                    sessionKey = key,
                    expectedHubGen = hubGen,
                    requireMountedConsumer = true,
                )
            }
        }
    }

    internal fun ensureAgentSessionStubForTest(sessionKey: SessionKey, title: String) {
        sessionStreamCoordinator.ensureAgentSessionStub(sessionKey, title)
    }

    internal fun seedPreservedSessionStubForTest(session: Session) {
        synchronized(runtime.hubStorageLock) {
            runtime.searchOpenedSessions[session.key] = session
            _state.update { current ->
                current.copy(sessions = current.sessions.filterNot { it.key == session.key } + session)
            }
        }
    }

    internal fun ensureTerminalPreviewForTest(
        sessionKey: SessionKey,
        expectedHubGen: Long? = null,
        requireMountedConsumer: Boolean = false,
    ) {
        terminalCoordinator.ensureTerminalPreview(
            sessionKey = sessionKey,
            expectedHubGen = expectedHubGen,
            requireMountedConsumer = requireMountedConsumer,
        )
    }

    internal fun simulateHubRouteChangeForTest(newUrl: String) {
        synchronized(runtime.hubStorageLock) {
            agentModesCoordinator.onHubRouteChangedLocked(runtime.lifecycleGen, newUrl)
            runtime.activeHubUrl = newUrl
            _state.update { current ->
                val mode = current.workspaceMode as? WorkspaceMode.Live ?: return@update current
                val existingCreds = current.remoteScreenCredentials
                val refreshedWebAccess = runtime.resolveHubWebAccessLocked()
                val updatedCreds = RemoteScreenTargets.credentialsFor(
                    webAccess = refreshedWebAccess,
                    fallbackUrl = refreshedWebAccess?.hubUrl ?: newUrl,
                    token = runtime.activeToken,
                    fingerprint = runtime.activeFingerprint,
                    systemOrigins = runtime.activeSystemOrigins,
                )
                val updatedTargets = RemoteScreenTargets.rehydrateForRoute(
                    targets = current.remoteScreenTargets,
                    credentials = updatedCreds,
                )
                runtime.invalidateRemoteScreenPhasesForRouteChangeLocked(
                    previousTargets = current.remoteScreenTargets,
                    updatedTargets = updatedTargets,
                    previousCredentials = existingCreds,
                    updatedCredentials = updatedCreds,
                )
                current.copy(
                    workspaceMode = mode.copy(hubAddress = newUrl),
                    hubWebAccess = refreshedWebAccess,
                    remoteScreenCredentials = updatedCreds,
                    remoteScreenTargets = updatedTargets,
                    remoteScreenRouteEpoch = runtime.remoteScreenRouteEpoch,
                )
            }
        }
    }

    internal fun simulateSocketHelloDropForTest(expectedHubGen: Long? = null) {
        terminalCoordinator.onSocketReconnectReset(
            expectedHubGen = expectedHubGen ?: currentLifecycleGenForTest(),
            onlyIfDisconnected = true,
        )
    }

    internal fun runtimeForTest(): SpatialHubRuntime = runtime

    internal fun connectionCoordinatorForTest(): SpatialConnectionCoordinator = connectionCoordinator

    internal fun defaultManagerDiscoveryForTest(): SpatialDefaultManagerDiscovery = assistantDefaultManagerDiscovery

    internal fun assistantModelsCoordinatorForTest(): SpatialAssistantModelsCoordinator = assistantModelsCoordinator

    internal fun mutateStateForTest(transform: (SpatialUiState) -> SpatialUiState) {
        _state.update(transform)
    }

    companion object {
        internal const val DEMO_WORKSPACE_HUB_ID = "demo"
        const val DEFAULT_LOCAL_HUB_URL = SpatialHubEndpoints.DEFAULT_LOCAL_HUB_URL
        internal const val SSH_TUNNEL_STAGE = SpatialErrorFormatting.SSH_TUNNEL_STAGE
        internal const val SSH_TUNNEL_FAILED = SpatialErrorFormatting.SSH_TUNNEL_FAILED
        internal val ITEMS_AUTO_RETRY_DELAYS_MS = SpatialErrorFormatting.ITEMS_AUTO_RETRY_DELAYS_MS

        val shared: SpatialAppController = SpatialAppController()

        internal fun mergeSessionItems(existing: List<Item>, incoming: List<Item>): List<Item> =
            SpatialParityCodecs.mergeSessionItems(existing, incoming)
        internal fun parseHubDictationSettings(assistantJson: JsonObject): HubDictationSettings =
            SpatialParityCodecs.parseHubDictationSettings(assistantJson)
        internal fun filterAllowedHubUrls(address: String, candidates: List<String> = emptyList()): List<String> =
            SpatialHubEndpoints.filterAllowedHubUrls(address, candidates)
        internal fun pairedHubUrls(paired: PairedHub, previous: SecureHubStore.StoredHub?, loopback: Boolean): List<String> =
            SpatialHubEndpoints.pairedHubUrls(paired, previous, loopback)
        internal fun prioritizeLoopbackUrls(urls: List<String>): List<String> =
            SpatialHubEndpoints.prioritizeLoopbackUrls(urls)
        internal fun resolveHubWebAccess(
            liveUrl: String,
            allAllowedUrls: List<String>,
            token: String,
            fingerprint: String?,
            systemOrigins: Set<String>,
        ): HubWebAccess? = SpatialHubEndpoints.resolveHubWebAccess(liveUrl, allAllowedUrls, token, fingerprint, systemOrigins)
        fun buildAuthenticatedWebUrl(access: HubWebAccess, path: String): String? =
            SpatialHubEndpoints.buildAuthenticatedWebUrl(access, path)
        fun buildDesktopShellWebUrl(access: HubWebAccess, route: String): String? =
            SpatialHubEndpoints.buildDesktopShellWebUrl(access, route)
        internal fun parseLocalHealthPayload(endpoint: String, bodyText: String): LocalHubProbeState =
            SpatialHubEndpoints.parseLocalHealthPayload(endpoint, bodyText)
        internal fun parseInboxItems(root: JsonObject): List<InboxItemSummary> =
            SpatialParityCodecs.parseInboxItems(root)
        internal fun parseDirectionSummaries(root: JsonObject): List<DirectionSummary> =
            SpatialParityCodecs.parseDirectionSummaries(root)
        internal fun summarizeTokenUsage(days: List<UsageDay>, activeWindowsCount: Int = 0): TokenUsageSummary =
            SpatialParityCodecs.summarizeTokenUsage(days, activeWindowsCount)
        internal fun normalizeQuickAgentId(rawAgent: String): String =
            SpatialParityCodecs.normalizeQuickAgentId(rawAgent)
        internal fun buildApprovalReceipt(
            interaction: Interaction,
            submitted: Resolution,
            outcome: ResolveOutcome,
        ): SpatialApprovalReceipt? = SpatialParityCodecs.buildApprovalReceipt(interaction, submitted, outcome)
        internal fun formatCoreText(text: CoreText, languageTag: String = ""): String =
            SpatialErrorFormatting.formatCoreText(text, languageTag)
        internal fun formatPairingFailure(error: Throwable, languageTag: String = ""): String =
            SpatialErrorFormatting.formatPairingFailure(error, languageTag)
        internal fun formatUserFacingError(error: Throwable, languageTag: String = ""): String =
            SpatialErrorFormatting.formatUserFacingError(error, languageTag)
        internal const val MACHINES_PERIODIC_REFRESH_MS: Long = 60_000L

        internal fun classifySpatialItemsError(error: Throwable): Pair<ItemsErrorKind, Boolean> =
            SpatialErrorFormatting.classifySpatialItemsError(error)
    }
}
