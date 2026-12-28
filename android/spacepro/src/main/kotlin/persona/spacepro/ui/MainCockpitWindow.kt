package persona.spacepro.ui

import androidx.compose.animation.AnimatedVisibility
import androidx.compose.animation.Crossfade
import androidx.compose.animation.core.MutableTransitionState
import androidx.compose.animation.core.tween
import androidx.compose.foundation.background
import androidx.compose.foundation.clickable
import androidx.compose.foundation.isSystemInDarkTheme
import androidx.compose.foundation.layout.Arrangement
import androidx.compose.foundation.layout.Box
import androidx.compose.foundation.layout.Column
import androidx.compose.foundation.layout.PaddingValues
import androidx.compose.foundation.layout.Row
import androidx.compose.foundation.layout.Spacer
import androidx.compose.foundation.layout.defaultMinSize
import androidx.compose.foundation.layout.fillMaxHeight
import androidx.compose.foundation.layout.fillMaxSize
import androidx.compose.foundation.layout.fillMaxWidth
import androidx.compose.foundation.layout.padding
import androidx.compose.foundation.layout.size
import androidx.compose.foundation.layout.width
import androidx.compose.foundation.lazy.LazyColumn
import androidx.compose.foundation.lazy.items
import androidx.compose.foundation.shape.RoundedCornerShape
import androidx.compose.runtime.Composable
import androidx.compose.runtime.DisposableEffect
import androidx.compose.runtime.LaunchedEffect
import androidx.compose.runtime.collectAsState
import androidx.compose.runtime.getValue
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.remember
import androidx.compose.runtime.saveable.rememberSaveable
import androidx.compose.runtime.saveable.rememberSaveableStateHolder
import androidx.compose.runtime.setValue
import androidx.compose.ui.Alignment
import androidx.compose.ui.Modifier
import androidx.compose.ui.draw.clip
import androidx.compose.ui.graphics.Color
import androidx.compose.ui.input.key.KeyEventType
import androidx.compose.ui.input.key.onPreviewKeyEvent
import androidx.compose.ui.input.key.type
import androidx.compose.ui.platform.LocalContext
import androidx.compose.ui.platform.LocalLayoutDirection
import androidx.compose.ui.platform.LocalView
import androidx.compose.ui.res.painterResource
import androidx.compose.ui.res.stringResource
import androidx.compose.ui.semantics.Role
import androidx.compose.ui.semantics.clearAndSetSemantics
import androidx.compose.ui.semantics.contentDescription
import androidx.compose.ui.semantics.hideFromAccessibility
import androidx.compose.ui.semantics.heading
import androidx.compose.ui.semantics.role
import androidx.compose.ui.semantics.selected
import androidx.compose.ui.semantics.semantics
import androidx.compose.ui.text.style.TextOverflow
import androidx.compose.ui.unit.LayoutDirection
import androidx.compose.ui.unit.dp
import com.pico.spatial.ui.design.Button
import com.pico.spatial.ui.design.ButtonDefaults
import com.pico.spatial.ui.design.Divider
import com.pico.spatial.ui.design.Icon
import com.pico.spatial.ui.design.NumberBadge
import com.pico.spatial.ui.design.PicoTheme
import com.pico.spatial.ui.design.Text
import com.pico.spatial.ui.design.TitleBar
import com.pico.spatial.ui.design.windows.Subwindow
import com.pico.spatial.ui.design.windows.SubwindowPlacement
import com.pico.spatial.ui.design.windows.TabBar
import com.pico.spatial.ui.design.windows.Toolbar
import com.pico.spatial.ui.platform.ViewPoint
import kotlinx.coroutines.delay
import persona.core.contracts.Machine
import persona.core.contracts.Session
import persona.core.contracts.SessionKey
import persona.core.contracts.api.AssistantSearchResult
import persona.spacepro.state.AgentQuickFilter
import persona.spacepro.R
import persona.spacepro.hooks.PicoOsHooks
import persona.spacepro.remote.DemoWebAssetServer
import persona.spacepro.pairing.QrPairingScanActivity
import persona.spacepro.state.HubWebDestination
import persona.spacepro.state.PrimaryDestination
import persona.spacepro.state.SettingsSection
import persona.spacepro.state.SpatialAppController
import persona.spacepro.state.SpatialKeyboardShortcuts
import persona.spacepro.state.SpatialShortcutAction
import persona.spacepro.state.SpatialUiState
import persona.spacepro.state.SubwindowTab
import persona.spacepro.state.SubwindowMode
import persona.spacepro.state.WorkspaceMode
import persona.spacepro.state.showingOverview
import persona.spacepro.tunnel.SshTunnelForm

private enum class MainContentSlot {
    Connect,
    Session,
    Settings,
    WebParity,
    Assistant,
    Agents,
}

@Composable
fun MainCockpitWindow(
    controller: SpatialAppController,
    modifier: Modifier = Modifier,
) {
    DisposableEffect(controller) {
        controller.setMainCockpitSwarmVisible(true)
        onDispose { controller.setMainCockpitSwarmVisible(false) }
    }
    val state by controller.state.collectAsState()
    val context = LocalContext.current
    val hasBundledWebDemo = remember(context) {
        DemoWebAssetServer.hasBundledWebDemo(context.assets)
    }
    val useWebDemo = state.workspaceMode != WorkspaceMode.Demo || hasBundledWebDemo
    if (state.preferMacDesktopWebShell && useWebDemo) {
        DesktopWebPane(
            controller = controller,
            state = state,
            modifier = modifier,
        )
        return
    }
    CockpitContent(
        state = state,
        controller = controller,
        modifier = modifier,
    )
}

@Composable
private fun CockpitContent(
    state: SpatialUiState,
    controller: SpatialAppController,
    modifier: Modifier,
) {
    val context = LocalContext.current
    val hostView = LocalView.current
    val palette = LocalSpatialPalette.current
    val isRtl = LocalLayoutDirection.current == LayoutDirection.Rtl
    val hubGen = state.machineTelemetry.hubGeneration
    val answerDrafts = rememberSpatialAnswerDrafts(state)
    val overviewViewState = rememberSaveableStateHolder()
    DisposableEffect(overviewViewState, hubGen) {
        onDispose { overviewViewState.removeState(hubGen) }
    }
    val photoActions = remember(controller, context, hubGen) {
        PhotoComposerActions(
            onAttach = { key ->
                controller.attachPhoto(
                    context,
                    key,
                    expectedHubGen = hubGen,
                    expectedDictationOwner = persona.spacepro.state.SpatialDictationOwner.Cockpit,
                )
            },
            onRemove = { key, id ->
                controller.removePendingPhoto(
                    key,
                    id,
                    expectedHubGen = hubGen,
                    expectedDictationOwner = persona.spacepro.state.SpatialDictationOwner.Cockpit,
                )
            },
            onRetry = { key, id ->
                controller.retryPendingPhoto(
                    context,
                    key,
                    id,
                    expectedHubGen = hubGen,
                    expectedDictationOwner = persona.spacepro.state.SpatialDictationOwner.Cockpit,
                )
            },
        )
    }
    val starredActions = remember(controller, hubGen) {
        StarredMessageActions(
            onToggleStar = { session, row, speaker ->
                controller.toggleMessageStar(session, row, speaker, expectedHubGen = hubGen)
            },
            onUnstarSnapshot = { snapshot ->
                controller.unstarSnapshot(snapshot, expectedHubGen = hubGen)
            },
            onRefreshList = { controller.refreshStarredList(expectedHubGen = hubGen) },
            onRetryError = { controller.retryStarredMutationOrRefresh(expectedHubGen = hubGen) },
            onOpenSnapshot = { snapshot -> controller.openStarredSnapshot(snapshot, expectedHubGen = hubGen) },
        )
    }
    val worktreeCallbacks = remember(controller, hubGen) {
        WorktreeManagerCallbacks(
            onRefreshMachine = { machineId -> controller.refreshMachineWorktrees(machineId, expectedHubGen = hubGen) },
            onDismissFeedback = { machineId -> controller.dismissWorktreeMachineFeedback(machineId, expectedHubGen = hubGen) },
            onLaunchAgentInWorktree = { machineId, ws ->
                controller.startQuickAgentSession(
                    machineId = machineId,
                    cwd = ws.cwd,
                    workspaceId = ws.sourceId,
                    host = ws.source,
                    expectedHubGen = hubGen,
                )
            },
            onOpenCreate = { target -> controller.openCreateWorktree(target, expectedHubGen = hubGen) },
            onCloseCreate = { controller.closeCreateWorktree(expectedHubGen = hubGen) },
            onRetryPrepare = { sourceKey -> controller.prepareCreateWorktree(sourceKey, force = true, expectedHubGen = hubGen) },
            onUseBasicCreate = { sourceKey -> controller.switchToBasicCreateWorktree(sourceKey, expectedHubGen = hubGen) },
            onUpdateCreateDraft = { sourceKey, transform ->
                controller.updateCreateWorktreeDraft(sourceKey, expectedHubGen = hubGen, transform = transform)
            },
            onSearchSources = { sourceKey, query ->
                controller.searchWorktreeSources(sourceKey, query, expectedHubGen = hubGen)
            },
            onSavePreset = { sourceKey, name, dirs ->
                controller.saveWorktreePreset(sourceKey, name, dirs, expectedHubGen = hubGen)
            },
            onSubmitCreate = { sourceKey -> controller.submitCreateWorktree(sourceKey, expectedHubGen = hubGen) },
            onResetCreated = { sourceKey -> controller.resetCreatedWorktree(sourceKey, expectedHubGen = hubGen) },
            onOpenRename = { target -> controller.openRenameWorktree(target, expectedHubGen = hubGen) },
            onCloseRename = { controller.closeRenameWorktree(expectedHubGen = hubGen) },
            onConfirmRename = { target, newName -> controller.renameWorktree(target, newName, expectedHubGen = hubGen) },
            onOpenDelete = { target -> controller.openAndPreviewDeleteWorktree(target, expectedHubGen = hubGen) },
            onCloseDelete = { controller.closeDeleteWorktree(expectedHubGen = hubGen) },
            onConfirmDelete = { target, discard, delBranch ->
                controller.confirmDeleteWorktree(target, discard, delBranch, expectedHubGen = hubGen)
            },
            onReconcileDelete = { target -> controller.reconcileDeleteWorktree(target, expectedHubGen = hubGen) },
        )
    }
    val machineManagementCallbacks = remember(controller, hubGen) {
        MachineManagementCallbacks(
            onLoadRuntime = { machineId, force, owner ->
                controller.loadMachineRuntime(
                    machineId = machineId,
                    forceRefresh = force,
                    expectedHubGen = hubGen,
                    expectedManagerOwner = owner,
                )
            },
            onStartHerdr = { machineId, owner ->
                controller.startMachineHerdr(
                    machineId = machineId,
                    expectedHubGen = hubGen,
                    expectedManagerOwner = owner,
                )
            },
            onLoadLauncherQuota = { machineId, name, force, owner ->
                controller.loadMachineLauncherQuota(
                    machineId = machineId,
                    launcherName = name,
                    forceRefresh = force,
                    expectedHubGen = hubGen,
                    expectedManagerOwner = owner,
                )
            },
            onToggleGatewayQuotas = {
                controller.toggleGatewayQuotas(expectedHubGen = hubGen)
            },
            onRefreshGatewayQuotas = {
                controller.refreshGatewayQuotas(forceRefresh = true, expectedHubGen = hubGen)
            },
            onReconnect = { machineId, owner ->
                controller.reconnectMachine(
                    machineId = machineId,
                    expectedHubGen = hubGen,
                    expectedManagerOwner = owner,
                )
            },
            onDeploy = { machineId, owner ->
                controller.deployMachine(
                    machineId = machineId,
                    expectedHubGen = hubGen,
                    expectedManagerOwner = owner,
                )
            },
            onOpenRename = { machineId, owner ->
                controller.openRenameMachine(
                    machineId = machineId,
                    expectedHubGen = hubGen,
                    expectedManagerOwner = owner,
                )
            },
            onUpdateRenameDraft = { machineId, draftName, draftToken ->
                controller.updateRenameMachineDraft(
                    machineId = machineId,
                    draftName = draftName,
                    expectedDraftToken = draftToken,
                    expectedHubGen = hubGen,
                )
            },
            onCloseRename = { draftToken ->
                controller.closeRenameMachine(expectedDraftToken = draftToken, expectedHubGen = hubGen)
            },
            onSubmitRename = { machineId, overrideName, draftToken ->
                controller.submitRenameMachine(
                    machineId = machineId,
                    overrideName = overrideName,
                    expectedDraftToken = draftToken,
                    expectedHubGen = hubGen,
                )
            },
            onOpenRemoveConfirm = { machineId, owner ->
                controller.openRemoveMachineConfirm(
                    machineId = machineId,
                    expectedHubGen = hubGen,
                    expectedManagerOwner = owner,
                )
            },
            onCloseRemoveConfirm = { token ->
                controller.closeRemoveMachineConfirm(expectedConfirmToken = token, expectedHubGen = hubGen)
            },
            onConfirmRemove = { machineId, token ->
                controller.confirmRemoveMachine(machineId, confirmToken = token, expectedHubGen = hubGen)
            },
            onDismissMachineFeedback = { machineId, feedbackToken ->
                controller.dismissMachineManagementFeedback(
                    machineId = machineId,
                    expectedFeedbackToken = feedbackToken,
                    expectedHubGen = hubGen,
                )
            },
            onDismissGlobalFeedback = { feedbackToken ->
                controller.dismissGlobalMachineManagementFeedback(
                    expectedFeedbackToken = feedbackToken,
                    expectedHubGen = hubGen,
                )
            },
        )
    }
    val computerPairingCallbacks = remember(controller, hubGen) {
        ComputerPairingCallbacks(
            onToggleAddPanel = { controller.toggleAddComputerPanel(expectedHubGen = hubGen) },
            onOpenConfirmPanel = { machineId ->
                controller.openConfirmComputerPanel(machineId, expectedHubGen = hubGen)
            },
            onClosePanel = { controller.closeComputerPairingPanel(expectedHubGen = hubGen) },
            onSetOs = { os -> controller.setComputerPairingOs(os, expectedHubGen = hubGen) },
            onSelectManager = { mgr -> controller.selectComputerPairingManager(mgr, expectedHubGen = hubGen) },
            onRetryLoadRoster = { controller.retryLoadComputerPairingRoster(expectedHubGen = hubGen) },
            onUpdateName = { name -> controller.updateComputerPairingName(name, expectedHubGen = hubGen) },
            onSubmitAdd = { sessionToken ->
                controller.submitAddComputer(expectedSessionToken = sessionToken, expectedHubGen = hubGen)
            },
            onRequestNewLink = { machineId, sessionToken, incarnation ->
                controller.requestNewComputerPairingLink(
                    expectedMachineId = machineId,
                    expectedSessionToken = sessionToken,
                    expectedHubGen = hubGen,
                    expectedIncarnation = incarnation,
                )
            },
            onAnswerPanel = { machineId, sessionToken, confirm, incarnation ->
                controller.answerComputerPairing(
                    confirm = confirm,
                    expectedMachineId = machineId,
                    expectedSessionToken = sessionToken,
                    expectedHubGen = hubGen,
                    expectedIncarnation = incarnation,
                )
            },
            onRemoveBlockingPending = { machineId, sessionToken, incarnation ->
                controller.removeBlockingPendingComputer(
                    machineId = machineId,
                    expectedSessionToken = sessionToken,
                    expectedHubGen = hubGen,
                    expectedIncarnation = incarnation,
                )
            },
            onAnswerInlinePending = { machineId, confirm, incarnation ->
                controller.answerInlinePendingComputer(
                    machineId = machineId,
                    confirm = confirm,
                    expectedHubGen = hubGen,
                    expectedIncarnation = incarnation,
                )
            },
            onSimulateDemoJoined = { controller.simulateDemoComputerJoined(expectedHubGen = hubGen) },
            onRefreshPairingStatus = { controller.refreshComputerPairingStatus(expectedHubGen = hubGen) },
            onDismissBlockingFailure = { opId ->
                controller.dismissBlockingRemovalFailure(opId, expectedHubGen = hubGen)
            },
        )
    }
    val portPreviewCallbacks = remember(controller, hubGen) {
        PortPreviewCallbacks(
            onOpenPort = { machineId, port, path, secure, listed, title, configEpoch ->
                controller.openPortPreview(
                    machineId = machineId,
                    port = port,
                    path = path,
                    secure = secure,
                    listed = listed,
                    title = title,
                    expectedHubGen = hubGen,
                    expectedConfigEpoch = configEpoch,
                )
            },
            onProbePort = { machineId, port, configEpoch ->
                controller.probePort(
                    machineId = machineId,
                    port = port,
                    expectedHubGen = hubGen,
                    expectedConfigEpoch = configEpoch,
                )
            },
            onUpdateCustomPort = { machineId, rawPort, configEpoch ->
                controller.updateCustomPortDraft(machineId, rawPort, expectedHubGen = hubGen, expectedConfigEpoch = configEpoch)
            },
            onUpdateCustomPath = { machineId, rawPath, configEpoch ->
                controller.updateCustomPathDraft(machineId, rawPath, expectedHubGen = hubGen, expectedConfigEpoch = configEpoch)
            },
            onSetCustomSecure = { machineId, secure, configEpoch ->
                controller.setCustomPortSecure(machineId, secure, expectedHubGen = hubGen, expectedConfigEpoch = configEpoch)
            },
            onProbeCustomPort = { machineId, configEpoch ->
                controller.probeCustomPort(machineId, expectedHubGen = hubGen, expectedConfigEpoch = configEpoch)
            },
            onOpenCustomPort = { machineId, configEpoch ->
                controller.openCustomPort(machineId, expectedHubGen = hubGen, expectedConfigEpoch = configEpoch)
            },
            onReloadPreview = { token -> controller.reloadActivePortPreview(expectedPreviewToken = token, expectedHubGen = hubGen) },
            onClosePreview = { token -> controller.closeActivePortPreview(expectedPreviewToken = token, expectedHubGen = hubGen) },
            onWebError = { token, detail ->
                controller.reportActivePortPreviewWebError(token, detail, expectedHubGen = hubGen)
            },
            onIsolationUnsupported = { token ->
                controller.reportActivePortPreviewIsolationUnsupported(token, expectedHubGen = hubGen)
            },
        )
    }
    val knowledgeCallbacks = remember(controller, hubGen) {
        KnowledgeWorkbenchCallbacks(
            onSelectKind = { kind -> controller.selectKnowledgeKind(kind, expectedHubGen = hubGen) },
            onSelectTag = { tag -> controller.selectKnowledgeTag(tag, expectedHubGen = hubGen) },
            onRefresh = { controller.refreshKnowledge(expectedHubGen = hubGen) },
            onSearchQueryChange = { q -> controller.updateKnowledgeSearch(q, expectedHubGen = hubGen) },
            onOpenEntry = { kind, id, query -> controller.openKnowledgeEntry(kind, id, query, expectedHubGen = hubGen) },
            onCloseEntry = { controller.closeKnowledgeEntry(expectedHubGen = hubGen) },
            onDismissFeedback = { controller.dismissKnowledgeFeedback(expectedHubGen = hubGen) },
            onDismissLessonConflictDraft = { controller.dismissKnowledgeLessonConflictDraft(expectedHubGen = hubGen) },
            onSaveEntryMetadata = { kind, id, draft ->
                controller.saveKnowledgeEntryMetadata(kind, id, draft, expectedHubGen = hubGen)
            },
            onMutateMilestone = { projectId, edit ->
                controller.mutateProjectMilestone(projectId, edit, expectedHubGen = hubGen)
            },
            onUndoTreeEdit = { projectId -> controller.undoProjectTreeEdit(projectId, expectedHubGen = hubGen) },
            onRemoveLink = { entryKind, entryId, linkKind, linkId, lockLists ->
                controller.removeKnowledgeRelatedLink(entryKind, entryId, linkKind, linkId, lockLists, expectedHubGen = hubGen)
            },
            onRestoreLink = { entryKind, entryId, linkKind, linkId ->
                controller.restoreKnowledgeRelatedLink(entryKind, entryId, linkKind, linkId, expectedHubGen = hubGen)
            },
            onReloadLessons = { projectId -> controller.reloadProjectLessons(projectId, expectedHubGen = hubGen) },
            onEditLesson = { projectId, lessonId, text ->
                controller.editProjectLesson(projectId, lessonId, text, expectedHubGen = hubGen)
            },
            onDeleteLesson = { projectId, lessonId ->
                controller.deleteProjectLesson(projectId, lessonId, expectedHubGen = hubGen)
            },
            onSetTopicsCuration = { enabled ->
                controller.setKnowledgeTopicsCurationEnabled(enabled, expectedHubGen = hubGen)
            },
            onOpenAgentSession = { key ->
                controller.openHubWebDestination(null, expectedHubGen = hubGen)
                controller.openAgentInSubwindow(key, SubwindowTab.Chat, expectedHubGen = hubGen)
            },
            assistantMemory = AssistantMemoryActions(
                onSelectSection = { section -> controller.selectAssistantMemorySection(section, expectedHubGen = hubGen) },
                onRefresh = { controller.refreshAssistantMemory(expectedHubGen = hubGen) },
                onDismissFeedback = { controller.dismissAssistantMemoryFeedback(expectedHubGen = hubGen) },
                onSaveNotes = { text -> controller.saveAssistantNotes(text, expectedHubGen = hubGen) },
                onSaveMemoryFile = { name, content, isUpdate ->
                    controller.saveAssistantMemoryFile(name, content, isUpdate = isUpdate, expectedHubGen = hubGen)
                },
                onEditMemoryCard = { name, rev, title, category, body ->
                    controller.editAssistantMemoryCard(name, rev, title, category, body, expectedHubGen = hubGen)
                },
                onDeleteMemoryFile = { name -> controller.deleteAssistantMemoryFile(name, expectedHubGen = hubGen) },
                onUndoMemoryDream = { runId -> controller.undoAssistantMemoryDream(runId, expectedHubGen = hubGen) },
                onSavePlace = { id, name, addr, lat, lon, radius ->
                    controller.saveAssistantPlace(id, name, addr, lat, lon, radius, expectedHubGen = hubGen)
                },
                onDeletePlace = { id -> controller.deleteAssistantPlace(id, expectedHubGen = hubGen) },
                onSelectTrack = { slug -> controller.selectAssistantTrack(slug, expectedHubGen = hubGen) },
                onReloadSpaceMd = { slug -> controller.reloadAssistantSpaceMd(slug, expectedHubGen = hubGen) },
                onCreateTrack = { title, rawSlug, kind, desc, categories ->
                    controller.createAssistantTrack(title, rawSlug, kind, desc, categories, expectedHubGen = hubGen)
                },
                onUpdateTrack = { slug, rev, title, desc, categories ->
                    controller.updateAssistantTrack(slug, rev, title, desc, categories, expectedHubGen = hubGen)
                },
                onToggleArchiveTrack = { slug, rev, archived ->
                    controller.toggleArchiveAssistantTrack(slug, rev, archived, expectedHubGen = hubGen)
                },
                onSaveSpaceMd = { slug, baseDigest, originalContent, humanEdits ->
                    controller.saveAssistantSpaceMd(slug, baseDigest, originalContent, humanEdits, expectedHubGen = hubGen)
                },
            ),
        )
    }
    val extensionsCallbacks = remember(controller, hubGen) {
        ExtensionsWorkbenchCallbacks(
            onOpenExtension = { id, manager ->
                controller.openExtensionDetail(id, expectedHubGen = hubGen, manager = manager)
            },
            onReloadExtension = { controller.reloadExtensionDetail(expectedHubGen = hubGen) },
            onCloseExtension = { controller.closeExtensionDetail(expectedHubGen = hubGen) },
            onDismissFeedback = { controller.dismissExtensionFeedback(expectedHubGen = hubGen) },
            onDismissCascade = { controller.dismissExtensionCascadePrompt(expectedHubGen = hubGen) },
            onRefreshGlobalAutoUpgrades = { controller.refreshGlobalExtensionAutoUpgrades(expectedHubGen = hubGen) },
            onSetGlobalAutoUpgrades = { auto, owner, ownerEpoch ->
                controller.setGlobalExtensionAutoUpgrades(
                    auto = auto,
                    expectedHubGen = hubGen,
                    expectedOwner = owner,
                    expectedOwnerEpoch = ownerEpoch,
                )
            },
            onSetEnabled = { id, enabled, cascade, packConfirmed, expectedCascadeToken ->
                controller.setExtensionEnabled(
                    id = id,
                    enabled = enabled,
                    cascade = cascade,
                    packConfirmed = packConfirmed,
                    expectedHubGen = hubGen,
                    expectedCascadeToken = expectedCascadeToken,
                )
            },
            onSetAutoUpgrade = { id, auto -> controller.setExtensionAutoUpgrade(id, auto, expectedHubGen = hubGen) },
            onSetContribution = { id, point, contribId, enabled ->
                controller.setExtensionContribution(id, point, contribId, enabled, expectedHubGen = hubGen)
            },
            onUpdateDraftField = { path, value ->
                controller.updateExtensionDraftField(path, value, expectedHubGen = hubGen)
            },
            onSaveFieldImmediately = { id, path, value ->
                controller.saveExtensionConfigFieldImmediately(id, path, value, expectedHubGen = hubGen)
            },
            onUpdateDraftNumber = { path, rawText, integer ->
                controller.updateExtensionDraftNumber(path, rawText, integer, expectedHubGen = hubGen)
            },
            onResetDraft = { controller.resetExtensionDraft(expectedHubGen = hubGen) },
            onSaveConfig = { id -> controller.saveExtensionConfig(id, expectedHubGen = hubGen) },
            onDiscardConflictAndReload = { id ->
                controller.discardExtensionConflictDraftAndReload(id, expectedHubGen = hubGen)
            },
            onSetSecret = { id, name, value, isRef ->
                controller.setExtensionSecret(id, name, value, isRef, expectedHubGen = hubGen)
            },
            onClearSecret = { id, name -> controller.clearExtensionSecret(id, name, expectedHubGen = hubGen) },
            onRemoveHandoffRule = { id, ruleId ->
                controller.removeExtensionHandoffRule(id, ruleId, expectedHubGen = hubGen)
            },
        )
    }
    val extensionMarketsCallbacks = remember(controller, hubGen) {
        ExtensionMarketsCallbacks(
            onSelectTab = { tab -> controller.selectExtensionsTab(tab, expectedHubGen = hubGen) },
            onSetMarketsRegistryOpen = { open -> controller.setExtensionMarketsRegistryOpen(open, expectedHubGen = hubGen) },
            onDismissFeedback = { controller.dismissExtensionMarketFeedback(expectedHubGen = hubGen) },
            onDismissPartialUninstall = { controller.dismissExtensionPartialUninstall(expectedHubGen = hubGen) },
            onDismissRemovalWarnings = { controller.dismissExtensionRemovalWarnings(expectedHubGen = hubGen) },
            onUpdateSearchQuery = { query -> controller.updateExtensionCatalogQuery(query, expectedHubGen = hubGen) },
            onSelectMarket = { marketId -> controller.selectExtensionCatalogMarket(marketId, expectedHubGen = hubGen) },
            onRefreshCatalog = { force -> controller.refreshExtensionCatalog(forceRefresh = force, expectedHubGen = hubGen) },
            onAddMarket = { spec, token, owner, ownerEpoch ->
                controller.addExtensionMarket(spec, token, expectedHubGen = hubGen, expectedOwner = owner, expectedOwnerEpoch = ownerEpoch)
            },
            onRefreshMarket = { id, owner, ownerEpoch ->
                controller.refreshExtensionMarket(id, expectedHubGen = hubGen, expectedOwner = owner, expectedOwnerEpoch = ownerEpoch)
            },
            onSetMarketToken = { id, token, owner, ownerEpoch ->
                controller.setExtensionMarketToken(id, token, expectedHubGen = hubGen, expectedOwner = owner, expectedOwnerEpoch = ownerEpoch)
            },
            onRemoveMarket = { id, owner, ownerEpoch ->
                controller.removeExtensionMarket(id, expectedHubGen = hubGen, expectedOwner = owner, expectedOwnerEpoch = ownerEpoch)
            },
            onStartPreview = { market, extId, upgradeOf, owner, defaultOnly, ownerEpoch ->
                controller.startExtensionMarketPreview(
                    market = market,
                    extensionId = extId,
                    upgradeOf = upgradeOf,
                    expectedHubGen = hubGen,
                    targetOwner = owner,
                    defaultManagerOnly = defaultOnly,
                    expectedOwnerEpoch = ownerEpoch,
                )
            },
            onConfirmPreview = { consent ->
                controller.confirmExtensionMarketPreview(expectedHubGen = hubGen, expectedConsent = consent)
            },
            onDismissPreview = { controller.dismissExtensionMarketPreview(expectedHubGen = hubGen) },
            onRetryOperation = { controller.retryExtensionMarketOperation(expectedHubGen = hubGen) },
            onCancelOperation = { controller.cancelExtensionMarketOperation(expectedHubGen = hubGen) },
            onOpenUninstallPrompt = { id, name, isPack, owner, defaultOnly, ownerEpoch ->
                controller.openExtensionUninstallPrompt(
                    extensionId = id,
                    extensionName = name,
                    isPack = isPack,
                    expectedHubGen = hubGen,
                    targetOwner = owner,
                    defaultManagerOnly = defaultOnly,
                    expectedOwnerEpoch = ownerEpoch,
                )
            },
            onUpdateUninstallOptions = { keepData, includeMembers, promptToken ->
                controller.updateExtensionUninstallOptions(keepData, includeMembers, expectedHubGen = hubGen, expectedPromptToken = promptToken)
            },
            onDismissUninstallPrompt = { promptToken ->
                controller.dismissExtensionUninstallPrompt(expectedHubGen = hubGen, expectedPromptToken = promptToken)
            },
            onConfirmUninstall = { cascade, promptToken ->
                controller.confirmExtensionUninstall(cascade, expectedHubGen = hubGen, expectedPromptToken = promptToken)
            },
        )
    }
    val todosDeepCallbacks = remember(controller, hubGen) {
        TodosDeepCallbacks(
            onDismissFeedback = { controller.dismissTodosFeedback(expectedHubGen = hubGen) },
            onLoadTodoDetail = { id, force ->
                controller.loadTodoDetail(id, force, expectedHubGen = hubGen)
            },
            onUpdateDetails = { id, title, notes ->
                controller.updateTodoDetails(id, title, notes, expectedHubGen = hubGen)
            },
            onSetPriority = { id, priority ->
                controller.setTodoPriority(id, priority, expectedHubGen = hubGen)
            },
            onSetDueDay = { id, day ->
                controller.setTodoDueDay(id, day, expectedHubGen = hubGen)
            },
            onClearDue = { id -> controller.clearTodoDue(id, expectedHubGen = hubGen) },
            onSetSeen = { id, seen -> controller.setTodoSeen(id, seen, expectedHubGen = hubGen) },
            onDeleteTodo = { id -> controller.deleteTodo(id, expectedHubGen = hubGen) },
            onLoadMoreHistory = { controller.loadMoreDoneTodoHistory(expectedHubGen = hubGen) },
            onLoadDecisions = { id, force -> controller.loadTodoDecisions(id, force, expectedHubGen = hubGen) },
            onAddDecision = { id, q, c, r, sup ->
                controller.addTodoDecision(id, q, c, r, sup, expectedHubGen = hubGen)
            },
            onSetBatchQueueOpen = { open -> controller.setTodoBatchQueueOpen(open, expectedHubGen = hubGen) },
            onStageBatchOption = { key, opt -> controller.stageTodoBatchDecisionOption(key, opt, expectedHubGen = hubGen) },
            onStageBatchReply = { key, reply -> controller.stageTodoBatchDecisionReply(key, reply, expectedHubGen = hubGen) },
            onSubmitBatch = { controller.submitStagedTodoBatchDecisions(expectedHubGen = hubGen) },
            onCheckWatch = { id, parkAt -> controller.checkTaskWatch(id, parkAt, expectedHubGen = hubGen) },
            onStopWatch = { id, parkAt -> controller.stopTaskWatch(id, parkAt, expectedHubGen = hubGen) },
        )
    }
    val inboxDeepCallbacks = remember(controller, hubGen) {
        InboxDeepCallbacks(
            onDismissFeedback = { controller.dismissInboxFeedback(expectedHubGen = hubGen) },
            onCollectNow = { controller.collectInboxNow(expectedHubGen = hubGen) },
            onLoadFolders = { force -> controller.loadInboxFolders(force, expectedHubGen = hubGen) },
            onSelectFolderFilter = { f -> controller.setInboxFolderFilter(f, expectedHubGen = hubGen) },
            onMoveFolder = { id, move -> controller.moveInboxItemFolder(id, move, expectedHubGen = hubGen) },
            onDraftReply = { id, instr -> controller.draftInboxReply(id, instr, expectedHubGen = hubGen) },
            onClearGeneratedDraft = { id -> controller.clearInboxGeneratedDraft(id, expectedHubGen = hubGen) },
            onActOnSuggestion = { id, ver, act, txt ->
                controller.actOnInboxSuggestion(id, ver, act, txt, expectedHubGen = hubGen)
            },
            onBulkAction = { ids, act -> controller.bulkActOnInboxItems(ids, act, expectedHubGen = hubGen) },
            onUndoBulk = { controller.undoLastInboxBulk(expectedHubGen = hubGen) },
            onToggleMutesPanel = { open -> controller.setInboxMutesPanelOpen(open, expectedHubGen = hubGen) },
            onReloadMutes = { controller.loadInboxMutes(force = true, expectedHubGen = hubGen) },
            onMuteItem = { id, tag -> controller.muteInboxItem(id, tag, expectedHubGen = hubGen) },
            onUnmute = { id, mgr -> controller.unmuteInboxSource(id, mgr, expectedHubGen = hubGen) },
            onCreateTask = { id, title, notes, markDone ->
                controller.createTaskFromInboxItem(id, title, notes, markDone, expectedHubGen = hubGen)
            },
            onLoadPersonalTodoSections = { mgr -> controller.loadPersonalTodoSections(mgr, expectedHubGen = hubGen) },
            onCreatePersonalTodo = { id, title, due, sec ->
                controller.createPersonalTodoFromInboxItem(id, title, due, sec, expectedHubGen = hubGen)
            },
            onHandOff = { id, txt -> controller.handOffInboxItem(id, txt, expectedHubGen = hubGen) },
        )
    }
    val terminalPaneCallbacks = remember(controller, hubGen) {
        TerminalPaneCallbacks(
            onRefreshPanes = { machineId -> controller.refreshMachineTerminalPanes(machineId, expectedHubGen = hubGen) },
            onOpenHomeShell = { machineId -> controller.openMachineHomeShell(machineId, expectedHubGen = hubGen) },
            onOpenPane = { machineId, pane, hostKind ->
                controller.openTerminalPaneItem(machineId, pane, hostKind, expectedHubGen = hubGen)
            },
            onOpenNewTab = { machineId, wsId, hostKind ->
                controller.openNewTerminalTab(machineId, wsId, hostKind, expectedHubGen = hubGen)
            },
            onSplitPane = { machineId, pane, dir, hostKind ->
                controller.splitTerminalPane(machineId, pane, dir, hostKind, expectedHubGen = hubGen)
            },
            onRenameTab = { machineId, tabId, label, hostKind ->
                controller.renameTerminalTab(machineId, tabId, label, hostKind, expectedHubGen = hubGen)
            },
            onClosePane = { machineId, pane, terminal, hostKind ->
                controller.closeTerminalPane(machineId, pane, terminal, hostKind, expectedHubGen = hubGen)
            },
            onCloseTab = { machineId, tabId, hostKind, terms ->
                controller.closeTerminalTab(machineId, tabId, hostKind, terms, expectedHubGen = hubGen)
            },
            onPreviewCloseFinished = { machineId -> controller.previewCloseFinishedPanes(machineId, expectedHubGen = hubGen) },
            onConfirmCloseFinished = { machineId, paneIds ->
                controller.confirmCloseFinishedPanes(machineId, paneIds, expectedHubGen = hubGen)
            },
            onDismissFinishedPreview = { machineId ->
                controller.dismissCloseFinishedPreview(machineId, expectedHubGen = hubGen)
            },
            onDismissError = { machineId ->
                controller.dismissTerminalPanesError(machineId, expectedHubGen = hubGen)
            },
            onDismissGitReceipt = { machineId ->
                controller.dismissTerminalGitReceipt(machineId, expectedHubGen = hubGen)
            },
            onGitAction = { machineId, op, pane, workspaceId, hostKind, expectedBranch, expectedCwd ->
                controller.gitTerminalPaneAction(
                    machineId,
                    op,
                    pane,
                    workspaceId,
                    hostKind,
                    expectedBranch = expectedBranch,
                    expectedCwd = expectedCwd,
                    expectedHubGen = hubGen,
                )
            },
            onRunAgentInPane = { machineId, pane, launcher, hostKind ->
                controller.runAgentInTerminalPane(machineId, pane, launcher, hostKind, expectedHubGen = hubGen)
            },
            onUpdateFontZoom = { key, zoom ->
                controller.updateTerminalFontZoom(key, zoom, expectedHubGen = hubGen)
            },
            onToggleSearch = { key ->
                controller.toggleTerminalSearch(key, expectedHubGen = hubGen)
            },
            onSearchQueryChange = { key, query ->
                controller.updateTerminalSearchQuery(key, query, expectedHubGen = hubGen)
            },
            onStepSearchMatch = { key, delta ->
                controller.stepTerminalSearchMatch(key, delta, expectedHubGen = hubGen)
            },
            onSendTerminalKeys = { key, keys, text ->
                controller.sendTerminalKeys(key, keys, text, expectedHubGen = hubGen)
            },
            onTakeOverTerminal = { key -> val _ = controller.takeOverTerminal(key, expectedHubGen = hubGen) },
        )
    }
    val swarmBoardActions = remember(controller) {
        SwarmBoardActions(
            onProbeSummary = { session, hubGen ->
                controller.probeSwarmSummary(session, expectedHubGen = hubGen)
            },
            onOpenBoard = { session, hubGen ->
                controller.openSwarmBoard(session, expectedHubGen = hubGen)
            },
            onCloseBoard = controller::closeSwarmBoard,
            onRefreshBoard = controller::refreshSwarmBoard,
            onSelectMemberFilter = controller::selectSwarmMemberFilter,
            onSelectThreadFilter = controller::selectSwarmThreadFilter,
            onToggleOnlyNew = controller::toggleSwarmOnlyNew,
            onToggleGoalExpanded = controller::toggleSwarmGoalExpanded,
            onOpenMemberSession = { member, openGen ->
                val _ = controller.openSwarmMemberSession(member, expectedOpenGeneration = openGen)
            },
            onVisibilityChanged = controller::reconcileSwarmBoardVisibility,
        )
    }
    val followPoints = remember(isRtl) {
        setOf(ViewPoint.Front, if (isRtl) ViewPoint.Right else ViewPoint.Left)
    }

    val activeSlot = when {
        state.settingsOpen -> MainContentSlot.Settings
        state.workspaceMode == WorkspaceMode.Unpaired -> MainContentSlot.Connect
        state.subwindowMode is SubwindowMode.TerminalPane -> MainContentSlot.Session
        state.primaryDestination == PrimaryDestination.Agents && state.subwindowMode is SubwindowMode.AgentInspector -> MainContentSlot.Session
        state.showingOverview || (state.primaryDestination == PrimaryDestination.Assistant && state.activeWebDestination != null) ->
            MainContentSlot.WebParity
        state.primaryDestination == PrimaryDestination.Assistant -> MainContentSlot.Assistant
        else -> MainContentSlot.Agents
    }

    val terminalFocused = activeSlot == MainContentSlot.Session && (
        (state.subwindowMode as? SubwindowMode.AgentInspector)?.tab == SubwindowTab.Terminal ||
            state.subwindowMode is SubwindowMode.TerminalPane
        )
    val canDismissLayer = state.quickSwitcherOpen ||
        persona.spacepro.state.SpatialSwarmBoardModel.isOpenInMainCockpit(state) ||
        state.subwindowMode != SubwindowMode.None ||
        state.settingsOpen ||
        state.activeWebDestination != null

    val visibleWritableSessionKey = persona.spacepro.state.SpatialDictationShortcutPolicy
        .resolveCockpitWritableComposerSession(state)
    val activeShortcutCapture = remember { mutableStateOf<Triple<persona.core.contracts.SessionKey, Long, Long>?>(null) }
    DisposableEffect(visibleWritableSessionKey, hubGen) {
        onDispose {
            val captured = activeShortcutCapture.value
            if (captured != null && captured.first == visibleWritableSessionKey && captured.second == hubGen) {
                activeShortcutCapture.value = null
                controller.stopInlineDictation(
                    sendNow = false,
                    expectedSessionKey = captured.first,
                    expectedHubGen = captured.second,
                    expectedCaptureToken = captured.third,
                    expectedOwner = persona.spacepro.state.SpatialDictationOwner.Cockpit,
                )
            }
        }
    }

    // Keep the cockpit mounted, but exclude every spatial root until the switcher finishes fading out.
    var switcherOpenedByKeyboard by remember { mutableStateOf(false) }
    val switcher = remember { MutableTransitionState(false) }
    switcher.targetState = state.quickSwitcherAvailable && state.quickSwitcherOpen
    val switching = switcher.currentState || switcher.targetState || !switcher.isIdle
    val cockpitSemantics = if (switching) {
        Modifier.clearAndSetSemantics { hideFromAccessibility() }
    } else {
        Modifier
    }

    Box(
        modifier = modifier
            .fillMaxSize()
            .adaptiveGlassSurface(
                fill = palette.windowGlass,
                rim = palette.rimLight,
                radius = SpatialTokens.WindowRadius,
            )
            .onPreviewKeyEvent { event ->
                if (event.type != KeyEventType.KeyDown) return@onPreviewKeyEvent false
                val native = event.nativeKeyEvent
                val action = SpatialKeyboardShortcuts.resolve(
                    keyCode = native.keyCode,
                    metaPressed = native.isMetaPressed,
                    ctrlPressed = native.isCtrlPressed,
                    altPressed = native.isAltPressed,
                    shiftPressed = native.isShiftPressed,
                    terminalActive = terminalFocused,
                    canDismissLayer = canDismissLayer,
                ) ?: return@onPreviewKeyEvent false
                when (action) {
                    SpatialShortcutAction.ToggleQuickSwitcher -> {
                        switcherOpenedByKeyboard = !state.quickSwitcherOpen
                        controller.toggleQuickSwitcher()
                    }
                    SpatialShortcutAction.OpenAssistant -> {
                        controller.closeQuickSwitcher()
                        controller.selectPrimaryDestination(PrimaryDestination.Assistant)
                    }
                    SpatialShortcutAction.OpenAgents -> {
                        controller.closeQuickSwitcher()
                        controller.selectPrimaryDestination(PrimaryDestination.Agents)
                    }
                    SpatialShortcutAction.OpenSettings -> {
                        controller.closeQuickSwitcher()
                        controller.openSettings(SettingsSection.Connection)
                    }
                    SpatialShortcutAction.ToggleSidebar -> controller.toggleSidebarCollapsed(context)
                    SpatialShortcutAction.NewAssistantChat -> {
                        controller.closeQuickSwitcher()
                        controller.createNewAssistantChat(expectedHubGen = hubGen)
                    }
                    SpatialShortcutAction.ToggleDictation -> {
                        when (val toggle = persona.spacepro.state.SpatialDictationShortcutPolicy.resolveCockpitToggleAction(state)) {
                            is persona.spacepro.state.CockpitDictationShortcutAction.Stop -> {
                                activeShortcutCapture.value = null
                                controller.stopInlineDictation(
                                    sendNow = false,
                                    expectedSessionKey = toggle.sessionKey,
                                    expectedHubGen = state.machineTelemetry.hubGeneration,
                                    expectedCaptureToken = state.voiceState.captureToken.takeIf { it > 0L },
                                    expectedOwner = persona.spacepro.state.SpatialDictationOwner.Cockpit,
                                )
                            }
                            is persona.spacepro.state.CockpitDictationShortcutAction.Start -> {
                                val captureHubGen = state.machineTelemetry.hubGeneration
                                val tok = controller.startInlineDictation(
                                    context,
                                    toggle.sessionKey,
                                    hostView,
                                    expectedHubGen = captureHubGen,
                                )
                                if (tok > 0L) {
                                    activeShortcutCapture.value = Triple(toggle.sessionKey, captureHubGen, tok)
                                }
                            }
                            persona.spacepro.state.CockpitDictationShortcutAction.Ignore -> Unit
                        }
                    }
                    SpatialShortcutAction.DismissTopLayer -> {
                        val _ = controller.handleBackNavigation()
                    }
                }
                true
            },
    ) {
        val reduceMotion = LocalSpatialReduceMotion.current
        Row(modifier = cockpitSemantics.fillMaxSize()) {
            AnimatedVisibility(
                visible = state.workspaceMode != WorkspaceMode.Unpaired && !state.sidebarCollapsed,
                enter = SpatialMotion.sidebarEnter(reduceMotion),
                exit = SpatialMotion.sidebarExit(reduceMotion),
            ) {
                SpatialInterface {
                    CockpitContextPane(
                        state = state,
                        controller = controller,
                        onOpenRemoteScreen = { machine ->
                            controller.openRemoteScreenWindow(
                                context,
                                machine,
                                expectedHubGen = state.machineTelemetry.hubGeneration,
                            )
                        },
                    )
                }
            }

            Column(
                modifier = Modifier
                    .weight(1f)
                    .fillMaxHeight()
                    .padding(SpatialTokens.CardInset)
                    .clip(RoundedCornerShape(SpatialTokens.CardRadius))
                    .background(palette.canvasSurface)
                    // The floating toolbar straddles the window edge. Keep the editor and the last row above it.
                    .then(if (state.needsYouCount > 0) Modifier.padding(bottom = SpatialTokens.OrnamentClearance) else Modifier),
            ) {
                if (activeSlot != MainContentSlot.Session && activeSlot != MainContentSlot.Connect) SpatialInterface {
                    CockpitTitleBar(
                        state = state,
                        activeSlot = activeSlot,
                        onCloseSettings = controller::closeSettings,
                        onCloseWebDestination = { controller.closeWorkbench(expectedHubGen = hubGen) },
                        onExitDemo = controller::exitDemo,
                        onOpenQuickSwitcher = {
                            switcherOpenedByKeyboard = false
                            controller.openQuickSwitcher()
                        },
                        onOverview = {
                            if (state.showingOverview || state.workspaceMode == WorkspaceMode.Unpaired) {
                                controller.openOrRecallOverviewWindow(context)
                            } else {
                                controller.openHubWebDestination(HubWebDestination.Overview, expectedHubGen = hubGen)
                            }
                        },
                        onToggleSidebar = { controller.toggleSidebarCollapsed(context) },
                    )
                }

                // Hub notices first; a photo problem (#21529) or permission receipt shows in the same strip.
                val photoNoticeText = state.photoNotice?.let { stringResource(photoFailureTextRes(it)) }
                val receiptNoticeText = state.approvalReceipt?.let { formatApprovalReceipt(it) }
                val notice = state.bannerNotice?.let { localizedNotice(it) } ?: photoNoticeText ?: receiptNoticeText
                AnimatedVisibility(
                    visible = notice != null,
                    enter = SpatialMotion.revealEnter(reduceMotion),
                    exit = SpatialMotion.revealExit(reduceMotion),
                ) {
                    notice?.let {
                        NoticeStrip(notice = it, onDismiss = controller::dismissBannerNotice)
                    }
                }

                val liveRecovery = (state.workspaceMode as? WorkspaceMode.Live)
                    ?.connectionState
                    ?.spatialPresentation()
                    ?.takeIf { it.showsRecoveryBanner }
                if (liveRecovery != null &&
                    activeSlot != MainContentSlot.Settings &&
                    activeSlot != MainContentSlot.Agents
                ) {
                    SpatialConnectionWarningBanner(
                        presentation = liveRecovery,
                        modifier = Modifier.padding(horizontal = 24.dp, vertical = 6.dp),
                    )
                }

                Box(modifier = Modifier.weight(1f).fillMaxWidth()) {
                    Crossfade(
                        targetState = activeSlot,
                        animationSpec = tween(durationMillis = if (reduceMotion) 0 else 180),
                        label = "main_slot_crossfade",
                    ) { slot ->
                        when (slot) {
                            MainContentSlot.Session -> {
                                val mode = state.subwindowMode
                                if (mode is SubwindowMode.AgentInspector || mode is SubwindowMode.TerminalPane) {
                                    CockpitDetail(
                                        state = state,
                                        answerDrafts = answerDrafts,
                                        controller = controller,
                                        mode = mode,
                                        photoActions = photoActions,
                                        terminalPaneCallbacks = terminalPaneCallbacks,
                                        onClose = controller::closeSubwindow,
                                    )
                                }
                            }
                            MainContentSlot.Connect -> ConnectionWelcome(
                                state = state,
                                onConnect = { controller.connectDetectedLocalHub(context) },
                                onRetry = controller::probeLocalMacHub,
                                onOtherMethods = controller::openManualPairingSettings,
                            )
                            MainContentSlot.Settings -> {
                                val sshTunnel by controller.sshTunnelView.collectAsState(initial = SshTunnelForm())
                                val sshActions = remember(controller) {
                                    SshTunnelActions(
                                        onOpen = controller::loadSshKey,
                                        onEdit = { field, value ->
                                            when (field) {
                                                SshField.Host -> controller.editSshTunnel(host = value)
                                                SshField.Port -> controller.editSshTunnel(port = value)
                                                SshField.User -> controller.editSshTunnel(user = value)
                                                SshField.TargetHost -> controller.editSshTunnel(targetHost = value)
                                                SshField.TargetPort -> controller.editSshTunnel(targetPort = value)
                                            }
                                        },
                                        onAlways = controller::setSshAlways,
                                        onTestAndSave = controller::testAndSaveSshTunnel,
                                        onDismissQuestion = controller::dismissSshQuestion,
                                        onDelete = controller::deleteSshTunnel,
                                    )
                                }
                                val deskPresetsActions = remember(controller, context) {
                                    DeskPresetsActions(
                                        onApplyPreset = { preset, hubGen ->
                                            val _ = controller.applyDeskPreset(context, preset, expectedHubGen = hubGen)
                                        },
                                        onSaveCurrentLayout = { hubGen ->
                                            val _ = controller.saveCurrentDeskLayout(context, expectedHubGen = hubGen)
                                        },
                                        onRestoreSavedLayout = { hubGen ->
                                            val _ = controller.restoreSavedWorkspace(
                                                context = context,
                                                expectedHubGen = hubGen,
                                                requireCompanionTarget = false,
                                            )
                                        },
                                        onClearSavedLayout = { hubGen ->
                                            controller.clearSavedDeskLayout(context, expectedHubGen = hubGen)
                                        },
                                        onSaveCustomPreset = { name, allowOverwrite, hubGen ->
                                            controller.saveCustomDeskPreset(
                                                context = context,
                                                name = name,
                                                allowOverwrite = allowOverwrite,
                                                expectedHubGen = hubGen,
                                            )
                                        },
                                        onApplyCustomPreset = { presetId, hubGen ->
                                            controller.applyCustomDeskPreset(context, presetId, expectedHubGen = hubGen)
                                        },
                                        onDeleteCustomPreset = { presetId, hubGen ->
                                            controller.deleteCustomDeskPreset(context, presetId, expectedHubGen = hubGen)
                                        },
                                    )
                                }
                                val serverSettingsActions = remember(controller) {
                                    ServerSettingsActions(
                                        onRefreshUpdates = { gen -> controller.refreshServerUpdates(expectedHubGen = gen) },
                                        onCheckUpdates = { gen -> controller.checkServerUpdates(expectedHubGen = gen) },
                                        onStopUpdateCheck = { gen -> controller.stopServerUpdateCheck(expectedHubGen = gen) },
                                        onStartUpdate = { now, gen, candidate ->
                                            controller.startServerUpdate(
                                                now = now,
                                                expectedHubGen = gen,
                                                expectedCandidate = candidate,
                                            )
                                        },
                                        onConfirmClientCompatUpdate = { gen, tok, candidate ->
                                            controller.confirmClientCompatUpdate(
                                                expectedConfirmToken = tok,
                                                expectedHubGen = gen,
                                                expectedCandidate = candidate,
                                            )
                                        },
                                        onDismissClientCompatUpdate = { gen, tok, candidate ->
                                            controller.dismissClientCompatConfirmation(
                                                expectedHubGen = gen,
                                                expectedConfirmToken = tok,
                                                expectedCandidate = candidate,
                                            )
                                        },
                                        onSetAutoUpdate = { enabled, gen, source ->
                                            controller.setServerAutoUpdate(
                                                enabled = enabled,
                                                expectedHubGen = gen,
                                                expectedSource = source,
                                            )
                                        },
                                        onCancelUpdate = { gen, target ->
                                            controller.cancelServerUpdate(expectedHubGen = gen, expectedTarget = target)
                                        },
                                        onRefreshDevices = { gen -> controller.refreshPairedDevices(expectedHubGen = gen) },
                                        onRequestRevokeDevice = { id, gen -> controller.requestRevokePairedDevice(id, expectedHubGen = gen) },
                                        onConfirmRevokeDevice = { id, gen -> controller.confirmRevokePairedDevice(id, expectedHubGen = gen) },
                                        onDismissRevokeDevice = { gen -> controller.dismissRevokePairedDevice(expectedHubGen = gen) },
                                        onRefreshNotifications = { gen -> controller.refreshServerNotifications(expectedHubGen = gen) },
                                        onSetLowDistraction = { enabled, gen -> controller.setLowDistractionMode(enabled, expectedHubGen = gen) },
                                        onSaveQuietHours = { enabled, start, end, gen ->
                                            controller.saveQuietHours(enabled, start, end, expectedHubGen = gen)
                                        },
                                        onUpdateQuietHoursDraft = { draft, gen ->
                                            controller.updateQuietHoursDraft(draft, expectedHubGen = gen)
                                        },
                                        onUpdateNotificationPrefs = { input, done, gen ->
                                            controller.updateServerNotificationPrefs(input = input, done = done, expectedHubGen = gen)
                                        },
                                        assistantThreads = AssistantThreadsActions(
                                            onRefresh = { includeArchived, gen ->
                                                controller.refreshAssistantThreads(includeArchived = includeArchived, expectedHubGen = gen)
                                            },
                                            onOpenThread = { key, gen ->
                                                controller.openAssistantThread(key, expectedHubGen = gen)
                                            },
                                            onRenameThread = { key, title, gen ->
                                                controller.renameAssistantThread(key, title, expectedHubGen = gen)
                                            },
                                            onTogglePin = { key, gen ->
                                                controller.togglePinAssistantThread(key, expectedHubGen = gen)
                                            },
                                            onArchiveThread = { key, gen ->
                                                controller.archiveAssistantThread(key, expectedHubGen = gen)
                                            },
                                            onUnarchiveThread = { key, gen ->
                                                controller.unarchiveAssistantThread(key, expectedHubGen = gen)
                                            },
                                            onCompactThread = { key, gen ->
                                                controller.compactAssistantThread(key, expectedHubGen = gen)
                                            },
                                            onDeleteThread = { key, gen ->
                                                controller.deleteAssistantThread(key, expectedHubGen = gen)
                                            },
                                            onStartNewMain = { carrySummary, gen ->
                                                controller.startNewMainAssistantThread(carrySummary, expectedHubGen = gen)
                                            },
                                            onClearMain = { gen ->
                                                controller.clearMainAssistantThread(expectedHubGen = gen)
                                            },
                                            onSetThreadGroup = { key, groupTag, gen ->
                                                controller.setAssistantThreadGroup(key, groupTag, expectedHubGen = gen)
                                            },
                                            onCreateGroup = { name, color, gen ->
                                                controller.createAssistantGroup(name, color, expectedHubGen = gen)
                                            },
                                            onRenameGroup = { fromTag, toName, gen ->
                                                controller.renameAssistantGroup(fromTag, toName, expectedHubGen = gen)
                                            },
                                            onReorderGroup = { tag, delta, gen ->
                                                controller.reorderAssistantGroup(tag, delta, expectedHubGen = gen)
                                            },
                                            onRecolorGroup = { tag, color, gen ->
                                                controller.recolorAssistantGroup(tag, color, expectedHubGen = gen)
                                            },
                                            onDeleteGroup = { tag, gen ->
                                                controller.deleteAssistantGroup(tag, expectedHubGen = gen)
                                            },
                                            onDismissFeedback = { gen ->
                                                controller.dismissAssistantThreadsFeedback(expectedHubGen = gen)
                                            },
                                        ),
                                        assistantRoutines = AssistantRoutinesActions(
                                            onRefresh = { gen -> controller.refreshAssistantRoutines(expectedHubGen = gen) },
                                            onSelectTagFilter = { tag, gen ->
                                                controller.selectAssistantRoutineTagFilter(tag, expectedHubGen = gen)
                                            },
                                            onDismissFeedback = { gen ->
                                                controller.dismissAssistantRoutinesFeedback(expectedHubGen = gen)
                                            },
                                            onPreviewCron = { expr, gen ->
                                                controller.previewAssistantRoutineCron(expr, expectedHubGen = gen)
                                            },
                                            onClearCronPreview = { gen ->
                                                controller.clearAssistantRoutineCronPreview(expectedHubGen = gen)
                                            },
                                            onSaveRoutine = { existingId, draft, gen ->
                                                controller.saveAssistantRoutine(existingId, draft, expectedHubGen = gen)
                                            },
                                            onToggleTaskEnabled = { taskId, enabled, gen ->
                                                controller.toggleAssistantRoutineEnabled(taskId, enabled, expectedHubGen = gen)
                                            },
                                            onDeleteTask = { taskId, gen ->
                                                controller.deleteAssistantRoutine(taskId, expectedHubGen = gen)
                                            },
                                            onRunTaskNow = { taskId, gen ->
                                                controller.runAssistantRoutineNow(taskId, expectedHubGen = gen)
                                            },
                                            onFreshNextRun = { taskId, gen ->
                                                controller.armFreshAssistantRoutineNextRun(taskId, expectedHubGen = gen)
                                            },
                                            onSkipNextRun = { taskId, at, gen ->
                                                controller.skipNextAssistantRoutineRun(taskId, at, expectedHubGen = gen)
                                            },
                                            onClearSkipNextRun = { taskId, at, token, gen ->
                                                controller.clearSkipNextAssistantRoutineRun(taskId, at, token, expectedHubGen = gen)
                                            },
                                            onRevokeStartGrant = { taskId, kind, gen ->
                                                controller.revokeAssistantRoutineStartGrant(taskId, kind, expectedHubGen = gen)
                                            },
                                            onOpenRunSession = { key, gen ->
                                                controller.openAssistantThread(key, expectedHubGen = gen)
                                            },
                                            onPauseWatch = { watchId, gen ->
                                                controller.pauseAssistantWatch(watchId, expectedHubGen = gen)
                                            },
                                            onResumeWatch = { watchId, gen ->
                                                controller.resumeAssistantWatch(watchId, expectedHubGen = gen)
                                            },
                                            onDeleteWatch = { watchId, gen ->
                                                controller.deleteAssistantWatch(watchId, expectedHubGen = gen)
                                            },
                                        ),
                                        assistantModels = AssistantModelsActions(
                                            onSyncScope = { gen ->
                                                controller.syncAssistantModelsScope(expectedHubGen = gen)
                                            },
                                            onRefresh = { gen, refreshLaunchers ->
                                                controller.refreshAssistantModels(
                                                    expectedHubGen = gen,
                                                    refreshLaunchers = refreshLaunchers,
                                                )
                                            },
                                            onSelectLauncher = { launcher, refresh, scopeToken, gen ->
                                                controller.selectAssistantLauncher(
                                                    launcherName = launcher,
                                                    refresh = refresh,
                                                    expectedScope = scopeToken,
                                                    expectedHubGen = gen,
                                                )
                                            },
                                            onApplyModelPick = { launcher, model, effort, scopeToken, gen ->
                                                controller.applyAssistantModelPick(
                                                    launcher = launcher,
                                                    model = model,
                                                    effort = effort,
                                                    expectedScope = scopeToken,
                                                    expectedHubGen = gen,
                                                )
                                            },
                                            onConfirmPendingSwitch = { opId, scopeToken, gen ->
                                                controller.confirmPendingAssistantSwitch(
                                                    expectedOperationId = opId,
                                                    expectedScope = scopeToken,
                                                    expectedHubGen = gen,
                                                )
                                            },
                                            onCancelPendingSwitch = { opId, gen ->
                                                controller.cancelPendingAssistantSwitch(
                                                    expectedOperationId = opId,
                                                    expectedHubGen = gen,
                                                )
                                            },
                                            onToggleModelPickPinned = { pinned, scopeToken, gen ->
                                                controller.toggleAssistantModelPickPinned(pinned, expectedScope = scopeToken, expectedHubGen = gen)
                                            },
                                            onClearModelPick = { scopeToken, gen ->
                                                controller.clearAssistantModelPick(expectedScope = scopeToken, expectedHubGen = gen)
                                            },
                                            onRestoreLastGood = { scopeToken, gen ->
                                                controller.restoreLastGoodAssistantModel(expectedScope = scopeToken, expectedHubGen = gen)
                                            },
                                            onSaveModelRole = { existingId, draft, scopeToken, gen ->
                                                controller.saveAssistantModelRole(existingId, draft, expectedScope = scopeToken, expectedHubGen = gen)
                                            },
                                            onDeleteModelRole = { roleId, rev, scopeToken, gen ->
                                                controller.deleteAssistantModelRole(
                                                    roleId,
                                                    expectedRevision = rev,
                                                    expectedScope = scopeToken,
                                                    expectedHubGen = gen,
                                                )
                                            },
                                            onProbeReadiness = { scopeToken, gen ->
                                                controller.probeAssistantReadiness(expectedScope = scopeToken, expectedHubGen = gen)
                                            },
                                            onSetReadinessDismissed = { dismissed, scopeToken, gen ->
                                                controller.setAssistantReadinessDismissed(dismissed, expectedScope = scopeToken, expectedHubGen = gen)
                                            },
                                            onDismissFeedback = { gen ->
                                                controller.dismissAssistantModelsFeedback(expectedHubGen = gen)
                                            },
                                        ),
                                        assistantGovernance = AssistantGovernanceActions(
                                            onSyncScope = { gen ->
                                                controller.syncAssistantGovernanceScope(expectedHubGen = gen)
                                            },
                                            onReopenSection = { gen ->
                                                controller.onAssistantGovernanceReopened(expectedHubGen = gen)
                                            },
                                            onRefresh = { gen ->
                                                controller.refreshAssistantGovernance(expectedHubGen = gen)
                                            },
                                            onRevokeAlwaysGrant = { hash, expectedGrant, scopeToken, gen ->
                                                controller.revokeAssistantAlwaysGrant(
                                                    hash,
                                                    expectedGrant = expectedGrant,
                                                    expectedScope = scopeToken,
                                                    expectedHubGen = gen,
                                                )
                                            },
                                            onRevokeStandingAuthorization = { id, expectedStanding, scopeToken, gen ->
                                                controller.revokeAssistantStandingAuthorization(
                                                    id,
                                                    expectedStanding = expectedStanding,
                                                    expectedScope = scopeToken,
                                                    expectedHubGen = gen,
                                                )
                                            },
                                            onRevokeTaskTrust = { key, expectedTaskTrust, scopeToken, gen ->
                                                controller.revokeAssistantTaskTrust(
                                                    key,
                                                    expectedTaskTrust = expectedTaskTrust,
                                                    expectedScope = scopeToken,
                                                    expectedHubGen = gen,
                                                )
                                            },
                                            onSetAgentCommunication = { enabled, scopeToken, gen ->
                                                controller.setAssistantAgentCommunication(enabled, expectedScope = scopeToken, expectedHubGen = gen)
                                            },
                                            onCheckOutboundApproval = { scopeToken, gen ->
                                                controller.checkAssistantOutboundApprovalStatus(expectedScope = scopeToken, expectedHubGen = gen)
                                            },
                                            onChangeConversationCategory = { cat, add, scopeToken, gen ->
                                                controller.changeAssistantConversationCategory(cat, add, expectedScope = scopeToken, expectedHubGen = gen)
                                            },
                                            onToggleExtensionCategory = { extId, cat, grant, rev, owner, scopeToken, gen, installFp ->
                                                controller.toggleAssistantExtensionCategory(
                                                    extId,
                                                    cat,
                                                    grant,
                                                    expectedRevision = rev,
                                                    expectedOwner = owner,
                                                    expectedScope = scopeToken,
                                                    expectedHubGen = gen,
                                                    expectedInstallFingerprint = installFp,
                                                )
                                            },
                                            onSetExtensionTrustLevel = { extId, trust, rev, owner, scopeToken, gen, installFp ->
                                                controller.setAssistantExtensionTrustLevel(
                                                    extId,
                                                    trust,
                                                    rev,
                                                    expectedOwner = owner,
                                                    expectedScope = scopeToken,
                                                    expectedHubGen = gen,
                                                    expectedInstallFingerprint = installFp,
                                                )
                                            },
                                            onSaveExtensionTrust = { extId, trust, cats, rev, owner, scopeToken, gen, installFp ->
                                                controller.saveAssistantExtensionTrust(
                                                    extId,
                                                    trust,
                                                    cats,
                                                    rev,
                                                    expectedOwner = owner,
                                                    expectedScope = scopeToken,
                                                    expectedHubGen = gen,
                                                    expectedInstallFingerprint = installFp,
                                                )
                                            },
                                            onSelectSkillsFilter = { filter, gen ->
                                                controller.selectAssistantSkillsFilter(filter, expectedHubGen = gen)
                                            },
                                            onSetSkillsQuery = { query, gen ->
                                                controller.setAssistantSkillsQuery(query, expectedHubGen = gen)
                                            },
                                            onLoadSkillDetail = { name, file, scopeToken, machineId, gen ->
                                                controller.loadAssistantSkillDetail(
                                                    name,
                                                    file,
                                                    expectedScope = scopeToken,
                                                    expectedMachineId = machineId,
                                                    expectedHubGen = gen,
                                                )
                                            },
                                            onCloseSkillDetail = { scopeToken, machineId, gen ->
                                                controller.closeAssistantSkillDetail(
                                                    expectedScope = scopeToken,
                                                    expectedMachineId = machineId,
                                                    expectedHubGen = gen,
                                                )
                                            },
                                            onDismissFeedback = { gen ->
                                                controller.dismissAssistantGovernanceFeedback(expectedHubGen = gen)
                                            },
                                            onAcknowledgeRestartWarning = { scopeToken, gen ->
                                                controller.acknowledgeAssistantAlwaysGrantRestartWarning(
                                                    expectedScope = scopeToken,
                                                    expectedHubGen = gen,
                                                )
                                            },
                                            onAcknowledgeResetWarning = { hash, scopeToken, gen ->
                                                controller.acknowledgeAssistantAlwaysGrantResetWarning(
                                                    keyHash = hash,
                                                    expectedScope = scopeToken,
                                                    expectedHubGen = gen,
                                                )
                                            },
                                            onRetryAlwaysGrantReset = { hash, scopeToken, gen ->
                                                controller.retryAssistantAlwaysGrantReset(
                                                    keyHash = hash,
                                                    expectedScope = scopeToken,
                                                    expectedHubGen = gen,
                                                )
                                            },
                                            onPrepareOwnerConfirmation = { extId, configured, rev, owner, scopeToken, gen, installFp ->
                                                controller.prepareAssistantOwnerConfirmation(
                                                    extensionId = extId,
                                                    configured = configured,
                                                    expectedRevision = rev,
                                                    expectedOwner = owner,
                                                    expectedScope = scopeToken,
                                                    expectedHubGen = gen,
                                                    expectedInstallFingerprint = installFp,
                                                )
                                            },
                                            onCancelOwnerConfirmation = { gen ->
                                                controller.cancelAssistantOwnerConfirmation(expectedHubGen = gen)
                                            },
                                        ),
                                    )
                                }
                                SettingsPane(
                                state = state,
                                onSelectSection = controller::selectSettingsSection,
                                onUpdateLink = controller::updatePairingLinkInput,
                                onUpdateToken = controller::updatePairingTokenInput,
                                onConnectHub = { controller.pairFromInputs(context) },
                                onConnectDetectedLocalHub = { controller.connectDetectedLocalHub(context) },
                                onRetryLocalProbe = controller::probeLocalMacHub,
                                onStartPasswordLogin = { address -> controller.startPasswordLogin(context, address) },
                                onDisconnectHub = { controller.disconnectHub(context) },
                                onReconnect = controller::reconnectHub,
                                onConfirmPendingPairLink = {
                                    controller.confirmPendingPairLink(
                                        context = context,
                                        expectedPromptEpoch = state.pendingPairLinkPromptEpoch,
                                        expectedDestructiveReset = state.pendingPairLinkResetsRoster,
                                    )
                                },
                                onDismissPendingPairLink = {
                                    controller.dismissPendingPairLink(expectedPromptEpoch = state.pendingPairLinkPromptEpoch)
                                },
                                onScanQr = { QrPairingScanActivity.launch(context) },
                                onExitDemo = controller::exitDemo,
                                onSelectLanguage = { tag -> controller.setLanguageSelection(context, tag) },
                                onSelectAppearance = { appearance -> controller.setSpatialAppearance(context, appearance) },
                                onSelectTypographyScale = { scale -> controller.setSpatialTypographyScale(context, scale) },
                                onLaunchSystemQr = {
                                    if (!PicoOsHooks.launchPicoSystemQrCenter(context)) {
                                        QrPairingScanActivity.launch(context)
                                    }
                                },
                                onOpenVoiceOrb = { PicoOsHooks.openVoiceOrbWindow(context) },
                                sshTunnel = sshTunnel,
                                sshActions = sshActions,
                                deskPresetsActions = deskPresetsActions,
                                serverSettingsActions = serverSettingsActions,
                                prepareWebViewSession = controller::prepareWebViewSession,
                            )
                            }

                            MainContentSlot.WebParity -> {
                                val dest = state.activeWebDestination ?: return@Crossfade
                                if (dest == HubWebDestination.Overview) {
                                    overviewViewState.SaveableStateProvider(hubGen) {
                                        SpatialOverviewPage(state, controller)
                                    }
                                } else if (!state.forceWebParity && dest in NativeSpatialWorkbenchDestinations) {
                                    SpatialWorkbenchPane(
                                        destination = dest,
                                        state = state,
                                        onRefresh = {
                                            if (dest == HubWebDestination.Machines) {
                                                controller.refreshMachinesWorkbench(expectedHubGen = hubGen)
                                            } else {
                                                controller.refreshHubParity()
                                            }
                                        },
                                        onOpenWebView = { controller.openHubWebDestination(dest, forceWeb = true, expectedHubGen = hubGen) },
                                        onToggleInboxDone = controller::setInboxItemDone,
                                        onCreateTodo = controller::createTodo,
                                        onToggleTodoDone = controller::setTodoDone,
                                        onRetryTodo = controller::retryTodoTask,
                                        onOpenAgentSession = { key ->
                                            controller.openHubWebDestination(null, expectedHubGen = hubGen)
                                            controller.openAgentInSubwindow(key, SubwindowTab.Chat, expectedHubGen = hubGen)
                                        },
                                        onOpenComputerSessions = { machineId ->
                                            controller.openComputerSessions(machineId, expectedHubGen = hubGen)
                                        },
                                        onOpenRemoteScreen = { machine ->
                                            controller.openRemoteScreenWindow(context, machine, expectedHubGen = hubGen)
                                        },
                                        onStartQuickAgentOnMachine = { machineId ->
                                            controller.openHubWebDestination(null, expectedHubGen = hubGen)
                                            controller.startQuickAgentSession(machineId = machineId, expectedHubGen = hubGen)
                                        },
                                        onLoadInboxThread = { itemId, feedId ->
                                            controller.loadInboxThread(itemId, feedId, expectedHubGen = hubGen)
                                        },
                                        onReplyInboxItem = controller::replyToInboxItem,
                                        onLoadInboxDoneHistory = controller::loadInboxDoneHistory,
                                        onAnswerTodoAsk = controller::answerTodoAsk,
                                        onStartTodoPlan = controller::startTodoPlan,
                                        onDismissTodoPlan = controller::dismissTodoPlan,
                                        onAcceptTodoDelivery = controller::acceptTodoDelivery,
                                        onRequestSecondOpinion = { targetKey, req ->
                                            controller.requestSecondOpinion(targetKey, req)
                                        },
                                        terminalPaneCallbacks = terminalPaneCallbacks,
                                        worktreeCallbacks = worktreeCallbacks,
                                        machineManagementCallbacks = machineManagementCallbacks,
                                        computerPairingCallbacks = computerPairingCallbacks,
                                        portPreviewCallbacks = portPreviewCallbacks,
                                        knowledgeCallbacks = knowledgeCallbacks,
                                        extensionsCallbacks = extensionsCallbacks,
                                        extensionMarketsCallbacks = extensionMarketsCallbacks,
                                        todosDeepCallbacks = todosDeepCallbacks,
                                        inboxDeepCallbacks = inboxDeepCallbacks,
                                        onLoadMachineHistory = { machineId, range, hubGen ->
                                            controller.loadMachineMetricsHistory(machineId, range, hubGen)
                                        },
                                        onAttachHistoryTrend = controller::attachMachineHistoryTrendConsumer,
                                        onDetachHistoryTrend = controller::detachMachineHistoryTrendConsumer,
                                        onAttachMachinesWorkbench = { controller.attachMachinesWorkbench(expectedHubGen = hubGen) },
                                        onDetachMachinesWorkbench = controller::detachMachinesWorkbench,
                                    )
                                } else {
                                    HubParityWebPane(
                                        destination = dest,
                                        state = state,
                                        onOpenNativeView = if (dest in NativeSpatialWorkbenchDestinations) {
                                            { controller.openHubWebDestination(dest, forceWeb = false, expectedHubGen = hubGen) }
                                        } else null,
                                        onOpenConnectionSettings = {
                                            controller.openHubWebDestination(null)
                                            controller.openSettings(SettingsSection.Connection)
                                        },
                                        prepareWebViewSession = controller::prepareWebViewSession,
                                    )
                                }
                            }

                            MainContentSlot.Assistant -> {
                                val assistantKey = state.activeAssistantSession?.key
                                val assistantHubGen = state.machineTelemetry.hubGeneration
                                val assistantCaptureToken = state.voiceState.captureToken.takeIf { it > 0L }
                                AssistantPane(
                                    state = state,
                                    onExpand = { if (controller.state.value.sidebarCollapsed) controller.toggleSidebarCollapsed(context) },
                                    voiceMeterFlow = controller.voiceMeter,
                                    onStartDictation = { key, view ->
                                        controller.startInlineDictation(context, key, view, expectedHubGen = assistantHubGen)
                                    },
                                    onStopDictation = { sendNow, explicitToken ->
                                        if (assistantKey != null) {
                                            controller.stopInlineDictation(
                                                sendNow = sendNow,
                                                expectedSessionKey = assistantKey,
                                                expectedHubGen = assistantHubGen,
                                                expectedCaptureToken = explicitToken ?: assistantCaptureToken,
                                                expectedOwner = persona.spacepro.state.SpatialDictationOwner.Cockpit,
                                            )
                                        }
                                    },
                                    onCancelDictation = { explicitToken ->
                                        if (assistantKey != null) {
                                            controller.cancelInlineDictation(
                                                expectedSessionKey = assistantKey,
                                                expectedHubGen = assistantHubGen,
                                                expectedCaptureToken = explicitToken ?: assistantCaptureToken,
                                                expectedOwner = persona.spacepro.state.SpatialDictationOwner.Cockpit,
                                            )
                                        }
                                    },
                                    onUpdateDraft = { key, draft ->
                                        controller.updateDraft(key, draft, expectedHubGen = assistantHubGen)
                                    },
                                    onSendMessage = { key, text, allowedPhotoIds, composerGen ->
                                        controller.sendMessage(
                                            sessionKey = key,
                                            rawText = text,
                                            expectedHubGen = assistantHubGen,
                                            expectedDictationOwner = persona.spacepro.state.SpatialDictationOwner.Cockpit,
                                            allowedPhotoIds = allowedPhotoIds,
                                            expectedComposerGen = composerGen,
                                        )
                                    },
                                    onSendQuickPrompt = { key, prompt ->
                                        controller.sendQuickPrompt(key, prompt, expectedHubGen = assistantHubGen)
                                    },
                                    onToggleToolGroup = controller::toggleToolGroupExpanded,
                                    onRetryItems = { key -> controller.retrySessionItems(key, expectedHubGen = assistantHubGen) },
                                    onLoadChatImage = { key, itemId ->
                                        controller.loadChatImage(key, itemId, expectedHubGen = assistantHubGen)
                                    },
                                    photoActions = photoActions,
                                    savedPromptActions = remember(controller, assistantHubGen) {
                                        SavedPromptActions(
                                            onRefresh = { controller.refreshSavedPrompts(expectedHubGen = assistantHubGen) },
                                            onSave = { id, name, text ->
                                                controller.saveSavedPrompt(id, name, text, expectedHubGen = assistantHubGen)
                                            },
                                            onDelete = { id, expectedName, expectedText ->
                                                controller.deleteSavedPrompt(id, expectedName, expectedText, expectedHubGen = assistantHubGen)
                                            },
                                            onMove = { id, delta ->
                                                controller.moveSavedPrompt(id, delta, expectedHubGen = assistantHubGen)
                                            },
                                        )
                                    },
                                    starredActions = starredActions,
                                    swarmBoardActions = swarmBoardActions,
                                    transcriptPagingActions = remember(controller, assistantHubGen) {
                                        TranscriptPagingActions(
                                            onLoadOlder = { key -> controller.loadOlderSessionItems(key, expectedHubGen = assistantHubGen) },
                                            onExpandFullItem = { key, itemId -> controller.expandFullItem(key, itemId, expectedHubGen = assistantHubGen) },
                                            onWorkPage = { key, request -> controller.loadWorkPage(key, request, assistantHubGen) },
                                        )
                                    },
                                    onClearHighlightedMessage = controller::clearHighlightedMessage,
                                )
                            }

                            MainContentSlot.Agents -> SpatialInterface {
                                AgentsPane(
                                    state = state,
                                    onSelectFilter = controller::selectAgentFilter,
                                    onInspectSession = { key ->
                                        controller.openAgentInSubwindow(key, state.initialAgentTab(key), expectedHubGen = hubGen)
                                    },
                                    onPopOutSession = { key ->
                                        controller.popOutAgentWindow(context, key, expectedHubGen = hubGen)
                                    },
                                    onOpenRemoteScreen = { machine ->
                                        controller.openRemoteScreenWindow(context, machine, expectedHubGen = hubGen)
                                    },
                                    loadLaunchers = controller::quickAgentLaunchers,
                                    onStartQuickAgent = { machineId, launcher ->
                                        controller.startQuickAgentSession(
                                            machineId = machineId,
                                            agent = launcher.agentType,
                                            launcherName = launcher.name,
                                            expectedHubGen = hubGen,
                                        )
                                    },
                                    onOpenConnectionSettings = controller::openManualPairingSettings,
                                    onRefreshArchivedSessions = { controller.refreshArchivedAgentSessions() },
                                    onRestoreArchivedSession = controller::restoreArchivedAgentSession,
                                )
                            }
                        }
                    }
                }
            }
        }

        // Super Rule 3 & docs/apple/vision.md: Assistant and Agents are the only primary destinations in TabBar.
        // PICO OS TabBar's own glass pill follows OS dark mode, so unselected icon ink tracks system dark theme.
        val assistantTabLabel = stringResource(R.string.spacepro_nav_assistant)
        val agentsTabLabel = stringResource(R.string.spacepro_nav_agents)
        val assistantSelected = !state.settingsOpen && state.primaryDestination == PrimaryDestination.Assistant
        val agentsSelected = !state.settingsOpen && state.primaryDestination == PrimaryDestination.Agents
        val unselectedTabInk = SpatialPalettes.systemChromeInk(systemDark = isSystemInDarkTheme())
        if (state.workspaceMode != WorkspaceMode.Unpaired && !switching) TabBar(followViewpoints = followPoints) {
            item(
                selected = assistantSelected,
                onClick = {
                    controller.selectPrimaryDestination(PrimaryDestination.Assistant)
                },
                modifier = cockpitSemantics.semantics(mergeDescendants = true) {
                    contentDescription = assistantTabLabel
                    role = Role.Tab
                },
                mainContent = {
                    Icon(
                        painter = painterResource(R.drawable.ic_spacepro_assistant),
                        contentDescription = null,
                        tint = if (assistantSelected) Color.White else unselectedTabInk,
                    )
                },
                badge = if (state.assistantNeedsYouCount > 0) {
                    { NumberBadge(number = state.assistantNeedsYouCount, modifier = cockpitSemantics) }
                } else null,
                supportContent = { Text(text = assistantTabLabel, style = spatialMetaStyle()) },
            )
            item(
                selected = agentsSelected,
                onClick = {
                    controller.selectPrimaryDestination(PrimaryDestination.Agents)
                },
                modifier = cockpitSemantics.semantics(mergeDescendants = true) {
                    contentDescription = agentsTabLabel
                    role = Role.Tab
                },
                mainContent = {
                    Icon(
                        painter = painterResource(R.drawable.ic_spacepro_agents),
                        contentDescription = null,
                        tint = if (agentsSelected) Color.White else unselectedTabInk,
                    )
                },
                badge = if (state.agentNeedsYouCount > 0) {
                    { NumberBadge(number = state.agentNeedsYouCount, modifier = cockpitSemantics) }
                } else null,
                supportContent = { Text(text = agentsTabLabel, style = spatialMetaStyle()) },
            )
        }

        if (!switching && state.subwindowMode is SubwindowMode.NeedsYouReviewer) {
            Subwindow(
                followViewpoints = setOf(ViewPoint.Front, ViewPoint.Right),
                placement = SubwindowPlacement.Right,
            ) {
                Box(modifier = cockpitSemantics) {
                    CockpitDetail(state, controller, state.subwindowMode, photoActions, answerDrafts, onClose = {
                        controller.closeNeedsYouReviewer(hubGen)
                    })
                }
            }
        }

        // Canonical Persona visionOS / PICO OS 6 bottom "Needs You" ornament (hidden when count == 0).
        if (!switching) VisionNeedsYouOrnament(
            modifier = cockpitSemantics,
            waitingCount = state.needsYouCount,
            followPoints = followPoints,
            onGo = controller::reviewNextNeedsYou,
        )

        AnimatedVisibility(
            visibleState = switcher,
            enter = SpatialMotion.fadeEnter(reduceMotion, durationMillis = 150),
            exit = SpatialMotion.fadeExit(reduceMotion, durationMillis = 120),
        ) {
            val switcherHubGen = state.machineTelemetry.hubGeneration
            val searchChatsForHub: suspend (String) -> List<AssistantSearchResult> =
                remember(controller, switcherHubGen) {
                    { q: String -> controller.searchAssistantChats(q, expectedHubGen = switcherHubGen) }
                }
            SpatialQuickSwitcherOverlay(
                state = state,
                focusSearch = switcherOpenedByKeyboard,
                savedWorkspace = state.savedWorkspace,
                onDismiss = controller::closeQuickSwitcher,
                onSearchChats = searchChatsForHub,
                onSelect = { target ->
                    controller.closeQuickSwitcher()
                    when (target) {
                        is QuickSwitchTarget.RestoreWorkspace -> {
                            val _ = controller.restoreSavedWorkspace(context, expectedHubGen = switcherHubGen)
                        }
                        is QuickSwitchTarget.AssistantChat -> {
                            controller.selectPrimaryDestination(PrimaryDestination.Assistant, expectedHubGen = switcherHubGen)
                            controller.selectAssistantSession(target.session.key, expectedHubGen = switcherHubGen)
                        }
                        is QuickSwitchTarget.RemoteChatHit -> {
                            controller.openAssistantSearchResult(
                                sessionKey = target.sessionKey,
                                title = target.title,
                                updatedAt = target.updatedAt,
                                expectedHubGen = switcherHubGen,
                            )
                        }
                        is QuickSwitchTarget.AgentSession -> {
                            controller.openAgentInSubwindow(target.session.key, SubwindowTab.Chat, expectedHubGen = switcherHubGen)
                        }
                        is QuickSwitchTarget.Workbench -> {
                            controller.selectPrimaryDestination(PrimaryDestination.Assistant, expectedHubGen = switcherHubGen)
                            controller.openHubWebDestination(target.destination, expectedHubGen = switcherHubGen)
                        }
                        is QuickSwitchTarget.RemoteScreen -> {
                            controller.openRemoteScreenWindow(context, target.machine, expectedHubGen = switcherHubGen)
                        }
                        is QuickSwitchTarget.StarredMessage -> {
                            controller.openStarredSnapshot(target.snapshot, expectedHubGen = switcherHubGen)
                        }
                    }
                },
            )
        }
    }
}

@Composable
private fun CockpitDetail(
    state: SpatialUiState,
    controller: SpatialAppController,
    mode: SubwindowMode,
    photoActions: PhotoComposerActions,
    answerDrafts: SpatialAnswerDrafts,
    terminalPaneCallbacks: TerminalPaneCallbacks = TerminalPaneCallbacks(),
    onClose: () -> Unit,
) {
    val context = LocalContext.current
    val detailSessionKey = (mode as? SubwindowMode.AgentInspector)?.sessionKey ?: state.activeConversationSession?.key
    val detailHubGen = state.machineTelemetry.hubGeneration
    val detailCaptureToken = state.voiceState.captureToken.takeIf { it > 0L }
    CompanionSubwindowContent(
        state = state,
        drafts = answerDrafts,
        voiceMeterFlow = controller.voiceMeter,
        mode = mode,
        onClose = onClose,
        onSwitchTab = controller::switchSubwindowTab,
        onPopOutAgent = { key -> controller.popOutAgentWindow(context, key, expectedHubGen = detailHubGen) },
        onOpenRemoteScreen = { machine -> controller.openRemoteScreenWindow(context, machine, expectedHubGen = detailHubGen) },
        onInterruptSession = { key -> controller.interruptSession(key, expectedHubGen = detailHubGen) },
        onSendTerminalKeys = { key, keys, text ->
            controller.sendTerminalKeys(key, keys, text, expectedHubGen = detailHubGen)
        },
        onTerminalViewport = { key, role, size ->
            controller.setTerminalViewport(key, role, size, expectedHubGen = detailHubGen)
        },
        onTerminalPanelGone = { key, role ->
            controller.releaseTerminalViewport(key, role, expectedHubGen = detailHubGen)
        },
        onStartDictation = { key, view ->
            controller.startInlineDictation(context, key, view, expectedHubGen = detailHubGen)
        },
        onStopDictation = { sendNow, explicitToken ->
            if (detailSessionKey != null) {
                controller.stopInlineDictation(
                    sendNow = sendNow,
                    expectedSessionKey = detailSessionKey,
                    expectedHubGen = detailHubGen,
                    expectedCaptureToken = explicitToken ?: detailCaptureToken,
                    expectedOwner = persona.spacepro.state.SpatialDictationOwner.Cockpit,
                )
            }
        },
        onCancelDictation = { explicitToken ->
            if (detailSessionKey != null) {
                controller.cancelInlineDictation(
                    expectedSessionKey = detailSessionKey,
                    expectedHubGen = detailHubGen,
                    expectedCaptureToken = explicitToken ?: detailCaptureToken,
                    expectedOwner = persona.spacepro.state.SpatialDictationOwner.Cockpit,
                )
            }
        },
        onUpdateDraft = { key, draft -> controller.updateDraft(key, draft, expectedHubGen = detailHubGen) },
        onSendMessage = { key, text, allowedPhotoIds, composerGen ->
            controller.sendMessage(
                sessionKey = key,
                rawText = text,
                expectedHubGen = detailHubGen,
                expectedDictationOwner = persona.spacepro.state.SpatialDictationOwner.Cockpit,
                allowedPhotoIds = allowedPhotoIds,
                expectedComposerGen = composerGen,
            )
        },
        onSendQuickPrompt = { key, prompt -> controller.sendQuickPrompt(key, prompt, expectedHubGen = detailHubGen) },
        onToggleToolGroup = controller::toggleToolGroupExpanded,
        photoActions = photoActions,
        starredActions = remember(controller, detailHubGen) {
            StarredMessageActions(
                onToggleStar = { session, row, speaker ->
                    controller.toggleMessageStar(session, row, speaker, expectedHubGen = detailHubGen)
                },
                onUnstarSnapshot = { snapshot ->
                    controller.unstarSnapshot(snapshot, expectedHubGen = detailHubGen)
                },
                onRefreshList = { controller.refreshStarredList(expectedHubGen = detailHubGen) },
                onRetryError = { controller.retryStarredMutationOrRefresh(expectedHubGen = detailHubGen) },
                onOpenSnapshot = { snapshot -> controller.openStarredSnapshot(snapshot, expectedHubGen = detailHubGen) },
            )
        },
        onClearHighlightedMessage = controller::clearHighlightedMessage,
        onMarkPlanRead = { id -> controller.markPlanReviewed(id, expectedHubGen = detailHubGen) },
        onResolveInteraction = { interaction, action, draft ->
            controller.resolveInteraction(interaction, action, draft, expectedHubGen = detailHubGen)
        },
        onRetryItems = { key -> controller.retrySessionItems(key, expectedHubGen = detailHubGen) },
        transcriptPagingActions = remember(controller, detailHubGen) {
            TranscriptPagingActions(
                onLoadOlder = { key -> controller.loadOlderSessionItems(key, expectedHubGen = detailHubGen) },
                onExpandFullItem = { key, itemId -> controller.expandFullItem(key, itemId, expectedHubGen = detailHubGen) },
                onWorkPage = { key, request -> controller.loadWorkPage(key, request, detailHubGen) },
            )
        },
        onLoadChatImage = { key, itemId -> controller.loadChatImage(key, itemId, expectedHubGen = detailHubGen) },
        onToggleSessionReviewPicker = { key -> controller.toggleSessionReviewPicker(key, expectedHubGen = detailHubGen) },
        onRefreshSessionReview = { key -> controller.refreshSessionReview(key, expectedHubGen = detailHubGen) },
        onStartSessionReview = { key, req -> controller.startSessionReview(key, req, expectedHubGen = detailHubGen) },
        onCloseSessionReviewPicker = { key -> controller.closeSessionReviewPicker(key, expectedHubGen = detailHubGen) },
        sessionFilesActions = remember(controller, detailHubGen) {
            SessionFilesActions(
                onRefreshChanges = { key -> controller.refreshSessionFiles(key, expectedHubGen = detailHubGen) },
                onToggleDiff = { key, path, staged ->
                    controller.toggleSessionFileDiff(key, path, staged, expectedHubGen = detailHubGen)
                },
                onSelectTab = { key, tab ->
                    controller.selectSessionFilesTab(key, tab, expectedHubGen = detailHubGen)
                },
                onBrowseDirectory = { key, path, force ->
                    controller.browseSessionDirectory(key, path, forceRefresh = force, expectedHubGen = detailHubGen)
                },
                onNavigateUp = { key ->
                    controller.navigateSessionDirectoryUp(key, expectedHubGen = detailHubGen)
                },
                onUpdateFileSearch = { key, query ->
                    controller.updateSessionFileSearch(key, query, expectedHubGen = detailHubGen)
                },
                onOpenFilePreview = { key, path ->
                    controller.openSessionFilePreview(key, path, expectedHubGen = detailHubGen)
                },
                onCloseFilePreview = { key ->
                    controller.closeSessionFilePreview(key, expectedHubGen = detailHubGen)
                },
                onInsertQuoteToDraft = { key, quote ->
                    controller.insertQuoteIntoDraft(key, quote, expectedHubGen = detailHubGen)
                },
                onLoadOlderTranscript = { key ->
                    controller.loadOlderSessionItems(key, expectedHubGen = detailHubGen)
                },
                onLoadExportVisualizationMeta = { key, items ->
                    controller.loadExportVisualizationMeta(key, items, expectedHubGen = detailHubGen)
                },
                transcriptMutations = TranscriptMutationActions(
                    onRemoveQueued = { key, index ->
                        controller.removeQueuedMessage(key, index, expectedHubGen = detailHubGen)
                    },
                    onSendQueuedNow = { key ->
                        controller.sendQueuedNow(key, expectedHubGen = detailHubGen)
                    },
                    onRetryUndelivered = { key, id ->
                        controller.retryUndeliveredMessage(key, id, expectedHubGen = detailHubGen)
                    },
                    onDeleteUndelivered = { key, id ->
                        controller.deleteUndeliveredMessage(key, id, expectedHubGen = detailHubGen)
                    },
                    onStopBackgroundAndSendUndelivered = { key, id ->
                        controller.stopBackgroundAndSendUndelivered(key, id, expectedHubGen = detailHubGen)
                    },
                    onForkAtItem = { key, itemId ->
                        controller.forkSessionAtItem(key, itemId, expectedHubGen = detailHubGen)
                    },
                    onRewindToMessage = { key, row, restore ->
                        controller.rewindSessionToMessage(key, row, restore, expectedHubGen = detailHubGen)
                    },
                    onEditMessageInPlace = { key, row, newText ->
                        controller.editSessionMessageInPlace(key, row, newText, expectedHubGen = detailHubGen)
                    },
                    onRetryPendingEditedSend = { key ->
                        controller.retryPendingEditedMessageSend(key, expectedHubGen = detailHubGen)
                    },
                    onDismissFeedback = { key ->
                        controller.dismissTranscriptMutationFeedback(key, expectedHubGen = detailHubGen)
                    },
                    onDismissPendingEditedSend = { key ->
                        controller.dismissPendingEditedMessageSend(key, expectedHubGen = detailHubGen)
                    },
                ),
                gitWrite = SessionGitWriteActions(
                    onDismissFeedback = { key ->
                        controller.dismissSessionGitWriteFeedback(key, expectedHubGen = detailHubGen)
                    },
                    onStageFiles = { key, paths, unstage ->
                        controller.stageSessionGitFiles(key, paths, unstage, expectedHubGen = detailHubGen)
                    },
                    onStageAll = { key, unstage ->
                        controller.stageAllSessionGitFiles(key, unstage, expectedHubGen = detailHubGen)
                    },
                    onCommit = { key, message ->
                        controller.commitSessionGitChanges(key, message, expectedHubGen = detailHubGen)
                    },
                    onPull = { key ->
                        controller.pullSessionGitBranch(key, expectedHubGen = detailHubGen)
                    },
                    onPush = { key, setUpstream ->
                        controller.pushSessionGitBranch(key, setUpstream, expectedHubGen = detailHubGen)
                    },
                    onLoadBranches = { key ->
                        controller.loadSessionGitBranches(key, expectedHubGen = detailHubGen)
                    },
                    onSwitchOrCreateBranch = { key, branch, create ->
                        controller.switchOrCreateSessionGitBranch(key, branch, create, expectedHubGen = detailHubGen)
                    },
                    onLoadStashes = { key ->
                        controller.loadSessionGitStashes(key, expectedHubGen = detailHubGen)
                    },
                    onPushStash = { key, message ->
                        controller.pushSessionGitStash(key, message, expectedHubGen = detailHubGen)
                    },
                    onMutateStash = { key, entry, op ->
                        controller.mutateSessionGitStash(key, entry, op, expectedHubGen = detailHubGen)
                    },
                    onLoadPullRequest = { key ->
                        controller.loadSessionGitPullRequest(key, expectedHubGen = detailHubGen)
                    },
                    onCreatePullRequest = { key, title, body, draft ->
                        controller.createSessionGitPullRequest(key, title, body, draft = draft, expectedHubGen = detailHubGen)
                    },
                    onMergePullRequest = { key, number, method, auto, autoOff ->
                        controller.mergeSessionGitPullRequest(key, number, method, auto, autoOff, expectedHubGen = detailHubGen)
                    },
                ),
            )
        },
        agentLifecycleActions = remember(controller, detailHubGen) {
            AgentLifecycleActions(
                onTogglePin = { key -> controller.toggleAgentPin(key, expectedHubGen = detailHubGen) },
                onToggleMute = { key -> controller.toggleAgentMute(key, expectedHubGen = detailHubGen) },
                onRename = { key, title -> controller.renameAgentSession(key, title, expectedHubGen = detailHubGen) },
                onFork = { key -> controller.forkAgentSession(key, expectedHubGen = detailHubGen) },
                onArchive = { key -> controller.archiveAgentSession(key, expectedHubGen = detailHubGen) },
                onCloseSession = { key -> controller.closeAgentSession(key, expectedHubGen = detailHubGen) },
                onDeleteSession = { key -> controller.deleteAgentSession(key, expectedHubGen = detailHubGen) },
                onRefreshArchived = { controller.refreshArchivedAgentSessions() },
                onRestoreArchived = controller::restoreArchivedAgentSession,
                onRefreshSnapshot = controller::verifyUncertainAgentSession,
                onDismissError = controller::dismissAgentLifecycleError,
            )
        },
        agentModeActions = remember(controller, detailHubGen) {
            AgentModeActions(
                onPrepare = controller::prepareAgentModes,
                onSetPermissionMode = { key, m -> controller.setAgentPermissionMode(key, m, expectedHubGen = detailHubGen) },
                onSetModelAndEffort = { key, modelId, effort ->
                    controller.setAgentModelAndEffort(key, modelId, effort, expectedHubGen = detailHubGen)
                },
                onSetEffortOnly = { key, effort -> controller.setAgentEffortOnly(key, effort, expectedHubGen = detailHubGen) },
                onSetSpeedTier = { key, speedId -> controller.setAgentSpeedTier(key, speedId, expectedHubGen = detailHubGen) },
                onSetUltracode = { key, enabled -> controller.setAgentUltracode(key, enabled, expectedHubGen = detailHubGen) },
                onDismissUltracodeLost = { key -> controller.dismissAgentUltracodeLost(key, expectedHubGen = detailHubGen) },
                onAttachSession = { key -> controller.attachAgentSession(key, expectedHubGen = detailHubGen) },
                onVerifyUncertain = controller::verifyUncertainAgentMode,
                onDismissError = controller::dismissAgentModeError,
            )
        },
        terminalPaneCallbacks = terminalPaneCallbacks,
        swarmBoardActions = remember(controller) {
            SwarmBoardActions(
                onProbeSummary = { session, hubGen ->
                    controller.probeSwarmSummary(session, expectedHubGen = hubGen)
                },
                onOpenBoard = { session, hubGen ->
                    controller.openSwarmBoard(session, expectedHubGen = hubGen)
                },
                onCloseBoard = controller::closeSwarmBoard,
                onRefreshBoard = controller::refreshSwarmBoard,
                onSelectMemberFilter = controller::selectSwarmMemberFilter,
                onSelectThreadFilter = controller::selectSwarmThreadFilter,
                onToggleOnlyNew = controller::toggleSwarmOnlyNew,
                onToggleGoalExpanded = controller::toggleSwarmGoalExpanded,
                onOpenMemberSession = { member, openGen ->
                    val _ = controller.openSwarmMemberSession(member, expectedOpenGeneration = openGen)
                },
                onVisibilityChanged = controller::reconcileSwarmBoardVisibility,
            )
        },
    )
}

/** Ordinary visits keep Chat. Choosing Needs you explicitly opens a real decision when one exists. */
internal fun SpatialUiState.initialAgentTab(key: SessionKey): SubwindowTab =
    if (agentFilter == AgentQuickFilter.NeedsYou && !actionableBySession[key].isNullOrEmpty()) {
        SubwindowTab.Approvals
    } else SubwindowTab.Chat

/** Keep the recent slice in its original order and retain older rows still in use or awaiting a reply. */
internal fun SpatialUiState.recentSidebarRows(
    sessions: List<Session>,
    limit: Int,
    selected: SessionKey?,
): List<Session> = if (sessions.size <= limit) sessions else sessions.filterIndexed { index, session ->
    index < limit || session.key == selected || isSessionNeedsYou(session)
}

@Composable
private fun CockpitContextPane(
    state: SpatialUiState,
    controller: SpatialAppController,
    onOpenRemoteScreen: (Machine) -> Unit,
) {
    val palette = LocalSpatialPalette.current
    var workspaceExpanded by rememberSaveable { mutableStateOf(false) }
    Column(
        modifier = Modifier
            .fillMaxHeight()
            .width(SpatialTokens.SidebarWidth)
            .padding(start = SpatialTokens.CardInset, top = SpatialTokens.CardInset, bottom = SpatialTokens.CardInset)
            .adaptiveGlassSurface(
                fill = palette.sidebarGlass,
                rim = palette.rimLight,
                radius = SpatialTokens.CardRadius,
            )
            .padding(SpatialTokens.GapCozy),
        verticalArrangement = Arrangement.spacedBy(SpatialTokens.GapCozy),
    ) {
        val context = LocalContext.current
        BrandStatusHeader(
            state = state,
            onCollapseSidebar = { controller.toggleSidebarCollapsed(context) },
        )

        ContextPaneRow(
            label = stringResource(R.string.spacepro_overview_title),
            selected = state.showingOverview,
            leading = { SpatialOverviewMark(selected = state.showingOverview) },
            onClick = {
                if (!state.showingOverview) {
                    controller.openHubWebDestination(
                        HubWebDestination.Overview, expectedHubGen = state.machineTelemetry.hubGeneration,
                    )
                }
            },
        )
        val activeAssistantKey = state.activeAssistantSession?.key
        val actionableBySession = state.actionableCountBySession
        val actionableByMachine = state.actionableCountByMachine

        val assistantHome = state.primaryDestination == PrimaryDestination.Assistant
        val sessions = if (assistantHome) state.assistantSessions else emptyList()
        val agents = if (assistantHome) state.agentSessions else emptyList()
        val recentRows = remember(sessions, activeAssistantKey, actionableBySession) {
            state.recentSidebarRows(sessions, limit = 6, selected = activeAssistantKey)
        }
        val computerRows = remember(agents, actionableBySession) {
            state.recentSidebarRows(agents, limit = 3, selected = null)
        }
        LazyColumn(
            modifier = Modifier.weight(1f).fillMaxWidth(),
            contentPadding = PaddingValues(vertical = SpatialTokens.MicroGap),
            verticalArrangement = Arrangement.spacedBy(SpatialTokens.GapMin),
        ) {
            if (state.primaryDestination == PrimaryDestination.Assistant) {
                if (sessions.isNotEmpty() || state.workspaceMode != WorkspaceMode.Unpaired) {
                    item(key = "assistant-header") {
                        Row(
                            modifier = Modifier.fillMaxWidth(),
                            verticalAlignment = Alignment.CenterVertically,
                            horizontalArrangement = Arrangement.SpaceBetween,
                        ) {
                            SidebarSectionHeader(
                                text = stringResource(
                                    if (sessions.isEmpty()) R.string.spacepro_new_chat else R.string.spacepro_recent_chats,
                                ),
                            )
                            SpatialSecondaryIconButton(
                                onClick = controller::createNewAssistantChat,
                                enabled = !state.creatingAssistantChat,
                                modifier = Modifier.spatialIconTarget(),
                            ) {
                                Icon(
                                    painter = painterResource(R.drawable.ic_spacepro_add),
                                    contentDescription = stringResource(
                                        if (state.creatingAssistantChat) R.string.spacepro_creating_chat else R.string.spacepro_new_chat,
                                    ),
                                    modifier = Modifier.size(SpatialTokens.SmallIcon),
                                )
                            }
                        }
                    }
                    items(recentRows, key = { "asst-${it.key.path}" }) { session ->
                        val isMain = session.sessionId == state.mainAssistantSessionId
                        val title = if (isMain) stringResource(R.string.spacepro_main_chat) else session.spatialDisplayTitle()
                        val pendingCount = actionableBySession[session.key] ?: 0
                        val isSelected = !state.settingsOpen &&
                            state.activeWebDestination == null &&
                            activeAssistantKey == session.key
                        ContextPaneRow(
                            label = title,
                            selected = isSelected,
                            detail = when {
                                state.isSessionNeedsYou(session) -> stringResource(agentStateLabelRes(state.agentRowState(session)))
                                !state.drafts[session.key].isNullOrBlank() || !state.pendingPhotos[session.key].isNullOrEmpty() ->
                                    stringResource(R.string.spacepro_chat_draft)
                                else -> null
                            },
                            leading = {
                                SpatialLeadingIcon(
                                    R.drawable.ic_lucide_message_circle,
                                    tint = if (isSelected) palette.strongAccentInk else palette.secondaryInk,
                                )
                            },
                            trailing = if (pendingCount > 0) {
                                { CountPill(count = pendingCount, accent = palette.strongAccentInk) }
                            } else null,
                            onClick = {
                                val sidebarHubGen = state.machineTelemetry.hubGeneration
                                controller.openHubWebDestination(null, expectedHubGen = sidebarHubGen)
                                controller.selectAssistantSession(session.key, expectedHubGen = sidebarHubGen)
                            },
                        )
                    }
                }

                if (computerRows.isNotEmpty()) {
                    item(key = "computer-sessions") {
                        SidebarSectionHeader(stringResource(R.string.spacepro_computer_sessions))
                    }
                    items(computerRows, key = { "agent-${it.key.path}" }) { session ->
                        val attention = state.isSessionNeedsYou(session)
                        val count = actionableBySession[session.key] ?: 0
                        ContextPaneRow(
                            label = session.spatialDisplayTitle(),
                            detail = if (attention) stringResource(agentStateLabelRes(state.agentRowState(session)))
                                else state.machineById[session.machineId]?.displayName,
                            trailing = if (count > 0) {
                                { CountPill(count, palette.strongAccentInk) }
                            } else null,
                            selected = false,
                            leading = { SessionMark(R.drawable.ic_lucide_terminal) },
                            onClick = {
                                controller.openAgentInSubwindow(
                                    session.key,
                                    SubwindowTab.Chat,
                                    expectedHubGen = state.machineTelemetry.hubGeneration,
                                )
                            },
                        )
                    }
                    item(key = "all-sessions") {
                        ContextPaneRow(stringResource(R.string.spacepro_all_sessions), selected = false,
                            leading = { SpatialLeadingIcon(R.drawable.ic_lucide_messages_square, tint = PicoTheme.colorScheme.labelSecondary) },
                            trailing = { SpatialLeadingIcon(R.drawable.ic_spacepro_arrow_right, tint = PicoTheme.colorScheme.labelTertiary) },
                            onClick = {
                                controller.selectPrimaryDestination(
                                    PrimaryDestination.Agents,
                                    expectedHubGen = state.machineTelemetry.hubGeneration,
                                )
                            })
                    }
                }

                item(key = "workspace-section") {
                    ContextPaneRow(
                        label = stringResource(R.string.spacepro_section_workspace),
                        selected = false,
                        leading = { SpatialLeadingIcon(R.drawable.ic_spacepro_folder, tint = PicoTheme.colorScheme.labelSecondary) },
                        trailing = {
                            val label = if (workspaceExpanded) R.string.spacepro_collapse else R.string.spacepro_expand
                            Text(stringResource(label), style = spatialMetaStyle(), color = PicoTheme.colorScheme.labelSecondary)
                        },
                        onClick = { workspaceExpanded = !workspaceExpanded },
                    )
                }

                if (workspaceExpanded) items(SpatialEntries.workbenches, key = { "ws-${it.name}" }) { dest ->
                    val badgeMeta = workspaceBadgeMeta(state, dest)
                    val isSelected = !state.settingsOpen && state.activeWebDestination == dest
                    ContextPaneRow(
                        label = stringResource(hubWebDestinationTitleRes(dest)),
                        selected = isSelected,
                        leading = {
                            Icon(
                                painter = painterResource(hubWebDestinationIconRes(dest)),
                                contentDescription = null,
                                modifier = Modifier.size(20.dp),
                                tint = if (isSelected) PicoTheme.colorScheme.labelPrimary else PicoTheme.colorScheme.labelSecondary,
                            )
                        },
                        trailing = badgeMeta?.let { meta ->
                            {
                                Text(
                                    text = meta,
                                    style = spatialMetaStyle(),
                                    color = PicoTheme.colorScheme.labelTertiary,
                                    maxLines = 1,
                                )
                            }
                        },
                        onClick = {
                            controller.closeSettings()
                            controller.openHubWebDestination(dest)
                        },
                    )
                }
            } else {
                item(key = "computers-header") {
                    SidebarSectionHeader(text = stringResource(R.string.spacepro_computers_heading))
                }
                item(key = "computers-all") {
                    ContextPaneRow(
                        label = stringResource(R.string.spacepro_all_computers),
                        selected = !state.settingsOpen && !state.showingOverview && state.selectedMachineFilterId == null,
                        trailing = if (state.agentSessions.isNotEmpty()) {
                            {
                                Text(
                                    text = state.agentSessions.size.toString(),
                                    style = spatialMetaStyle(),
                                    color = PicoTheme.colorScheme.labelTertiary,
                                    maxLines = 1,
                                )
                            }
                        } else null,
                        onClick = {
                            controller.selectMachineFilter(null, expectedHubGen = state.machineTelemetry.hubGeneration)
                        },
                    )
                }
                items(state.deduplicatedMachines, key = { "machine-${it.id}" }) { machine ->
                    val machinePending = actionableByMachine[machine.id] ?: 0
                    ContextPaneRow(
                        label = machine.displayName,
                        selected = !state.settingsOpen && !state.showingOverview && state.selectedMachineFilterId == machine.id,
                        leading = {
                            StatusDot(
                                color = if (machine.online) palette.unreadDot else PicoTheme.colorScheme.labelQuaternary,
                                size = 9.dp,
                            )
                        },
                        trailing = {
                            Row(
                                verticalAlignment = Alignment.CenterVertically,
                                horizontalArrangement = Arrangement.spacedBy(6.dp),
                            ) {
                                if (machinePending > 0) {
                                    CountPill(count = machinePending, accent = palette.needsYouText)
                                }
                                if (state.screenShareAllowed) {
                                    SpatialSecondaryIconButton(
                                        onClick = { onOpenRemoteScreen(machine) },
                                        enabled = !machine.pending && (machine.online || state.workspaceMode == WorkspaceMode.Demo),
                                        modifier = Modifier.spatialCompactHitTarget(),
                                    ) {
                                        Icon(
                                            painter = painterResource(R.drawable.ic_spacepro_screen),
                                            contentDescription = stringResource(R.string.spacepro_open_remote_screen),
                                            modifier = Modifier.size(20.dp),
                                        )
                                    }
                                }
                            }
                        },
                        onClick = {
                            controller.selectMachineFilter(machine.id, expectedHubGen = state.machineTelemetry.hubGeneration)
                        },
                    )
                }
            }
        }

        Divider(modifier = Modifier.fillMaxWidth())
        ContextPaneRow(
            label = stringResource(R.string.spacepro_nav_settings),
            selected = state.settingsOpen,
            leading = {
                Icon(
                    painter = painterResource(R.drawable.ic_spacepro_settings),
                    contentDescription = null,
                    modifier = Modifier.size(20.dp),
                    tint = if (state.settingsOpen) PicoTheme.colorScheme.labelPrimary else PicoTheme.colorScheme.labelSecondary,
                )
            },
            onClick = {
                controller.openHubWebDestination(null)
                controller.openSettings(SettingsSection.Connection)
            },
        )
    }
}

@Composable
private fun BrandStatusHeader(
    state: SpatialUiState,
    onCollapseSidebar: () -> Unit,
) {
    val palette = LocalSpatialPalette.current
    val (statusRes, dotColor, labelColor) = when (val mode = state.workspaceMode) {
        WorkspaceMode.Unpaired -> when {
            state.autoPairingInProgress -> Triple(R.string.spacepro_connecting_badge, palette.accent, PicoTheme.colorScheme.labelSecondary)
            state.localHubProbe.detected -> Triple(R.string.spacepro_local_hub_detected_title, palette.unreadDot, palette.positiveText)
            state.localHubProbe.probing -> Triple(R.string.spacepro_connecting_badge, palette.accent, PicoTheme.colorScheme.labelSecondary)
            else -> Triple(R.string.spacepro_offline_badge, PicoTheme.colorScheme.labelTertiary, PicoTheme.colorScheme.labelSecondary)
        }
        WorkspaceMode.Demo -> Triple(R.string.spacepro_demo_badge, palette.accent, PicoTheme.colorScheme.labelSecondary)
        is WorkspaceMode.Live -> {
            val presentation = mode.connectionState.spatialPresentation()
            Triple(
                presentation.badgeRes,
                presentation.tone.dotColor(palette, PicoTheme.colorScheme),
                presentation.tone.labelColor(palette, PicoTheme.colorScheme),
            )
        }
    }

    Row(
        modifier = Modifier.fillMaxWidth().padding(vertical = SpatialTokens.MicroGap),
        verticalAlignment = Alignment.CenterVertically,
        horizontalArrangement = Arrangement.spacedBy(SpatialTokens.GapCozy),
    ) {
        SpatialBrandMark()
        Column(
            modifier = Modifier.weight(1f),
            verticalArrangement = Arrangement.spacedBy(SpatialTokens.TightGap),
        ) {
            Text(
                text = stringResource(R.string.spacepro_app_name),
                style = spatialTitleStyle(),
                color = PicoTheme.colorScheme.labelPrimary,
                maxLines = 1,
            )
            Row(
                verticalAlignment = Alignment.CenterVertically,
                horizontalArrangement = Arrangement.spacedBy(8.dp),
            ) {
                StatusDot(color = dotColor, size = 8.dp)
                Text(
                    text = stringResource(statusRes),
                    style = spatialMetaStyle(),
                    color = labelColor,
                    maxLines = 1,
                    overflow = TextOverflow.Ellipsis,
                )
            }
        }
        SpatialSecondaryIconButton(
            onClick = onCollapseSidebar,
            modifier = Modifier.spatialCompactHitTarget(),
        ) {
            Icon(
                painter = painterResource(R.drawable.ic_spacepro_back),
                contentDescription = stringResource(R.string.spacepro_sidebar_hide),
                modifier = Modifier.size(18.dp),
            )
        }
    }
}

@Composable
private fun SidebarSectionHeader(text: String) {
    Text(
        text = text,
        style = spatialMetaStyle(),
        color = PicoTheme.colorScheme.labelSecondary,
        modifier = Modifier.padding(horizontal = SpatialTokens.InlineBannerPaddingVertical, vertical = SpatialTokens.MicroGap)
            .semantics { heading() },
        maxLines = 1,
    )
}

internal fun workspaceBadgeMeta(state: SpatialUiState, destination: HubWebDestination): String? = when (destination) {
    HubWebDestination.Inbox -> state.hubParity.openInboxCount.takeIf { it > 0 }?.toString()
    HubWebDestination.Todos -> state.hubParity.openTodosCount.takeIf { it > 0 }?.toString()
    HubWebDestination.TokenUsage -> state.hubParity.tokenUsage.sampleOn()?.total?.takeIf { it > 0L }?.let(::formatCompactTokens)
    HubWebDestination.Machines -> state.onlineMachineCount.takeIf { it > 0 }?.toString()
    HubWebDestination.Extensions -> state.hubParity.enabledExtensionsCount.takeIf { it > 0 }?.toString()
    HubWebDestination.Knowledge, HubWebDestination.Settings, HubWebDestination.Overview -> null
}

@Composable
internal fun CountPill(
    count: Int,
    accent: androidx.compose.ui.graphics.Color,
    fillAlpha: Float = 0.22f,
) {
    Box(
        modifier = Modifier
            .clip(RoundedCornerShape(SpatialTokens.PillRadius))
            .background(accent.copy(alpha = fillAlpha))
            .padding(horizontal = 10.dp, vertical = 4.dp),
        contentAlignment = Alignment.Center,
    ) {
        Text(
            text = count.toString(),
            style = spatialMetaStyle(),
            color = accent,
            maxLines = 1,
        )
    }
}

@Composable
private fun ContextPaneRow(
    label: String,
    selected: Boolean,
    detail: String? = null,
    leading: (@Composable () -> Unit)? = null,
    trailing: (@Composable () -> Unit)? = null,
    onClick: () -> Unit,
) {
    val palette = LocalSpatialPalette.current
    Row(
        modifier = Modifier
            .fillMaxWidth()
            .defaultMinSize(minHeight = SpatialTokens.HitMin)
            .clip(RoundedCornerShape(SpatialTokens.ControlRadius))
            .background(if (selected) palette.selectedSurface else Color.Transparent)
            .spatialAdaptiveHover()
            .semantics { this.selected = selected }
            .clickable(role = Role.Button, onClick = onClick)
            .padding(horizontal = SpatialTokens.FieldPaddingHorizontal, vertical = SpatialTokens.InlineBannerPaddingVertical),
        verticalAlignment = Alignment.CenterVertically,
        horizontalArrangement = Arrangement.spacedBy(12.dp),
    ) {
        leading?.invoke()
        Column(modifier = Modifier.weight(1f)) {
            Text(
                label,
                style = if (selected) spatialSubtitleStyle() else spatialBodyStyle(),
                color = if (selected) palette.strongAccentInk else palette.primaryInk,
                maxLines = 2,
                overflow = TextOverflow.Ellipsis,
            )
            if (detail != null) {
                Text(detail, style = spatialMetaStyle(), color = PicoTheme.colorScheme.labelSecondary,
                    maxLines = 1, overflow = TextOverflow.Ellipsis)
            }
        }
        trailing?.invoke()
    }
}

@Composable
private fun CockpitTitleBar(
    state: SpatialUiState,
    activeSlot: MainContentSlot,
    onCloseSettings: () -> Unit,
    onCloseWebDestination: () -> Unit,
    onExitDemo: () -> Unit,
    onOpenQuickSwitcher: () -> Unit,
    onOverview: () -> Unit,
    onToggleSidebar: () -> Unit,
) {
    val titleText = when (activeSlot) {
        MainContentSlot.Settings -> stringResource(R.string.spacepro_nav_settings)
        MainContentSlot.WebParity -> stringResource(
            hubWebDestinationTitleRes(state.activeWebDestination ?: HubWebDestination.Inbox),
        )
        MainContentSlot.Assistant -> {
            val active = state.activeAssistantSession
            if (active == null || active.sessionId == state.mainAssistantSessionId) {
                stringResource(R.string.spacepro_main_chat)
            } else {
                active.spatialDisplayTitle()
            }
        }
        MainContentSlot.Agents -> stringResource(R.string.spacepro_computer_sessions)
        MainContentSlot.Connect, MainContentSlot.Session -> return
    }

    TitleBar(
        title = {
            Text(
                text = titleText,
                modifier = Modifier.semantics { heading() },
                overflow = TextOverflow.Ellipsis,
                style = spatialTitleStyle(),
                color = PicoTheme.colorScheme.labelPrimary,
                maxLines = 1,
            )
        },
        leadingActions = when (activeSlot) {
            MainContentSlot.Settings -> {
                {
                    SpatialSecondaryIconButton(onClick = onCloseSettings, modifier = Modifier.spatialIconTarget()) {
                        Icon(
                            painter = painterResource(R.drawable.ic_spacepro_close),
                            contentDescription = stringResource(R.string.spacepro_close),
                            modifier = Modifier.size(22.dp),
                        )
                    }
                }
            }
            MainContentSlot.WebParity -> {
                {
                    SpatialSecondaryIconButton(onClick = onCloseWebDestination, modifier = Modifier.spatialIconTarget()) {
                        Icon(
                            painter = painterResource(R.drawable.ic_spacepro_back),
                            contentDescription = stringResource(R.string.spacepro_web_back),
                            modifier = Modifier.size(22.dp),
                        )
                    }
                }
            }
            else -> if (state.sidebarCollapsed && state.workspaceMode != WorkspaceMode.Unpaired) {
                {
                    SpatialSecondaryIconButton(onClick = onToggleSidebar, modifier = Modifier.spatialIconTarget()) {
                        Icon(
                            painter = painterResource(R.drawable.ic_spacepro_arrow_right),
                            contentDescription = stringResource(R.string.spacepro_sidebar_show),
                            modifier = Modifier.size(22.dp),
                        )
                    }
                }
            } else null
        },
        trailingActions = {
            val palette = LocalSpatialPalette.current
            Row(
                verticalAlignment = Alignment.CenterVertically,
                horizontalArrangement = Arrangement.spacedBy(SpatialTokens.GapCozy),
            ) {
                if (state.workspaceMode != WorkspaceMode.Unpaired) {
                    Button(
                        onClick = onOpenQuickSwitcher,
                        size = ButtonDefaults.Regular,
                        modifier = Modifier.spatialCompactHitTarget(),
                        colors = ButtonDefaults.buttonColors(
                            containerColor = palette.controlFill,
                            contentColor = palette.primaryInk,
                        ),
                    ) {
                        Text(
                            text = stringResource(R.string.spacepro_quick_switcher_open),
                            style = spatialMetaStyle(),
                            maxLines = 1,
                        )
                    }
                }
                // One Overview entry. When the sidebar is hidden it stays reachable from the title bar.
                if (state.sidebarCollapsed || state.showingOverview || state.workspaceMode == WorkspaceMode.Unpaired) {
                    OverviewWindowButton(
                        open = state.overviewWindowOpen && !state.overviewExcludedByFocus,
                        floating = state.showingOverview || state.workspaceMode == WorkspaceMode.Unpaired,
                        onClick = onOverview,
                    )
                }
                if (state.workspaceMode == WorkspaceMode.Demo) {
                    Button(
                        onClick = onExitDemo,
                        size = ButtonDefaults.Regular,
                        modifier = Modifier.spatialCompactHitTarget(),
                        colors = ButtonDefaults.buttonColors(
                            containerColor = palette.controlFill,
                            contentColor = palette.primaryInk,
                        ),
                    ) {
                        Text(text = stringResource(R.string.spacepro_exit_demo), style = spatialMetaStyle(), maxLines = 1)
                    }
                }
            }
        },
    )
}

/**
 * The collapsed sidebar keeps Overview here. Inside the page, this controls its spatial companion.
 * A recall reopens the companion in front of the user because the OS owns window positioning.
 */
@Composable
private fun OverviewWindowButton(open: Boolean, floating: Boolean, onClick: () -> Unit) {
    val palette = LocalSpatialPalette.current
    Button(
        onClick = onClick,
        size = ButtonDefaults.Regular,
        modifier = Modifier.spatialCompactHitTarget(),
        colors = ButtonDefaults.buttonColors(
            containerColor = palette.controlFill,
            contentColor = palette.primaryInk,
        ),
        leadingIcon = {
            if (floating) SpatialLeadingIcon(R.drawable.ic_spacepro_popout, tint = palette.strongAccentInk)
            else SpatialOverviewMark(selected = false)
        },
    ) {
        Text(
            text = stringResource(when {
                !floating -> R.string.spacepro_overview_open
                open -> R.string.spacepro_overview_recall
                else -> R.string.spacepro_overview_float
            }),
            style = spatialMetaStyle(),
            maxLines = 1,
        )
    }
}

@Composable
internal fun NoticeStrip(notice: String, onDismiss: () -> Unit) {
    val palette = LocalSpatialPalette.current
    Row(
        modifier = Modifier
            .fillMaxWidth()
            .padding(horizontal = 24.dp, vertical = 6.dp)
            .adaptiveGlassSurface(fill = palette.floatingGlass, rim = palette.rimLight)
            .padding(horizontal = 16.dp, vertical = 10.dp),
        verticalAlignment = Alignment.CenterVertically,
        horizontalArrangement = Arrangement.spacedBy(SpatialTokens.GapMin),
    ) {
        Text(
            text = notice,
            style = spatialBodyStyle(),
            color = PicoTheme.colorScheme.labelSecondary,
            modifier = Modifier.weight(1f),
            maxLines = 2,
        )
        SpatialSecondaryIconButton(onClick = onDismiss, modifier = Modifier.spatialIconTarget()) {
            Icon(
                painter = painterResource(R.drawable.ic_spacepro_close),
                contentDescription = stringResource(R.string.spacepro_close),
                modifier = Modifier.size(22.dp),
            )
        }
    }
}

/**
 * Canonical Persona visionOS / PICO OS 6 bottom "Needs You" floating glass ornament:
 * hidden completely when `waitingCount == 0`, styled in Persona's canonical Needs You Blue when active.
 */
@Composable
private fun VisionNeedsYouOrnament(
    modifier: Modifier,
    waitingCount: Int,
    followPoints: Set<ViewPoint>,
    onGo: () -> Unit,
) {
    val palette = LocalSpatialPalette.current
    var mounted by remember { mutableStateOf(waitingCount > 0) }
    var visible by remember { mutableStateOf(waitingCount > 0) }
    var displayedCount by remember { mutableStateOf(waitingCount.coerceAtLeast(1)) }

    val reduceMotion = LocalSpatialReduceMotion.current
    LaunchedEffect(waitingCount, reduceMotion) {
        if (waitingCount > 0) {
            displayedCount = waitingCount
            mounted = true
            visible = true
        } else if (mounted) {
            visible = false
            if (!reduceMotion) delay(200L)
            mounted = false
        }
    }

    if (!mounted) return

    Toolbar(followViewpoints = followPoints) {
        AnimatedVisibility(
            modifier = modifier,
            visible = visible,
            enter = SpatialMotion.ornamentEnter(reduceMotion),
            exit = SpatialMotion.ornamentExit(reduceMotion),
        ) {
            Row(
                modifier = Modifier
                    .adaptiveGlassSurface(
                        fill = palette.floatingGlass,
                        rim = palette.rimLight,
                        radius = SpatialTokens.PillRadius,
                        elevation = 4.dp,
                    )
                    .padding(start = 18.dp, end = 8.dp, top = 6.dp, bottom = 6.dp),
                verticalAlignment = Alignment.CenterVertically,
                horizontalArrangement = Arrangement.spacedBy(14.dp),
            ) {
                Icon(
                    painter = painterResource(R.drawable.ic_spacepro_bell),
                    contentDescription = null,
                    modifier = Modifier.size(20.dp),
                    tint = palette.needsYouDot,
                )
                Text(
                    text = stringResource(R.string.spacepro_needs_you_summary),
                    style = spatialSubtitleStyle(),
                    color = PicoTheme.colorScheme.labelPrimary,
                    maxLines = 1,
                )
                CountPill(count = displayedCount, accent = palette.strongAccentInk)
                Spacer(modifier = Modifier.width(2.dp))
                Button(
                    onClick = onGo,
                    enabled = waitingCount > 0,
                    size = ButtonDefaults.Regular,
                    modifier = Modifier.spatialHitTarget(),
                    colors = ButtonDefaults.buttonColors(
                        containerColor = palette.accentFill,
                        contentColor = palette.onAccent,
                    ),
                    trailingIcon = {
                        SpatialLeadingIcon(R.drawable.ic_spacepro_arrow_right, tint = palette.onAccent)
                    },
                ) {
                    Text(
                        text = stringResource(R.string.spacepro_needs_you_go),
                        style = spatialBodyStyle(),
                        maxLines = 1,
                    )
                }
            }
        }
    }
}
