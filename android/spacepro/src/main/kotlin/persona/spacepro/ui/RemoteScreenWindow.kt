package persona.spacepro.ui

import android.annotation.SuppressLint
import android.content.ClipDescription
import android.content.ClipboardManager
import android.content.Context
import android.graphics.Color as AndroidColor
import android.os.Handler
import android.os.Looper
import android.os.SystemClock
import android.view.MotionEvent
import android.webkit.JavascriptInterface
import android.webkit.WebView
import androidx.compose.foundation.gestures.awaitEachGesture
import androidx.compose.foundation.gestures.calculatePan
import androidx.compose.foundation.gestures.calculateZoom
import androidx.compose.foundation.layout.Arrangement
import androidx.compose.foundation.layout.Box
import androidx.compose.foundation.layout.Column
import androidx.compose.foundation.layout.ExperimentalLayoutApi
import androidx.compose.foundation.layout.FlowRow
import androidx.compose.foundation.layout.Row
import androidx.compose.foundation.layout.defaultMinSize
import androidx.compose.foundation.layout.fillMaxSize
import androidx.compose.foundation.layout.fillMaxWidth
import androidx.compose.foundation.layout.padding
import androidx.compose.foundation.shape.RoundedCornerShape
import androidx.compose.foundation.text.KeyboardActions
import androidx.compose.foundation.text.KeyboardOptions
import androidx.compose.runtime.Composable
import androidx.compose.runtime.DisposableEffect
import androidx.compose.runtime.LaunchedEffect
import androidx.compose.runtime.MutableFloatState
import androidx.compose.runtime.MutableIntState
import androidx.compose.runtime.collectAsState
import androidx.compose.runtime.getValue
import androidx.compose.runtime.key
import androidx.compose.runtime.mutableIntStateOf
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.remember
import androidx.compose.runtime.rememberCoroutineScope
import androidx.compose.runtime.rememberUpdatedState
import androidx.compose.runtime.setValue
import androidx.compose.ui.Alignment
import androidx.compose.ui.Modifier
import androidx.compose.ui.draw.clip
import androidx.compose.ui.graphics.graphicsLayer
import androidx.compose.ui.input.key.KeyEventType
import androidx.compose.ui.input.key.onPreviewKeyEvent
import androidx.compose.ui.input.key.type
import androidx.compose.ui.input.pointer.PointerEventPass
import androidx.compose.ui.input.pointer.pointerInput
import androidx.compose.ui.input.pointer.positionChanged
import androidx.compose.ui.layout.onSizeChanged
import androidx.compose.ui.platform.LocalContext
import androidx.compose.ui.res.stringResource
import androidx.compose.ui.text.input.ImeAction
import androidx.compose.ui.unit.dp
import androidx.compose.ui.viewinterop.AndroidView
import com.pico.spatial.ui.design.Button
import com.pico.spatial.ui.design.ButtonDefaults
import com.pico.spatial.ui.design.PicoTheme
import com.pico.spatial.ui.design.Text
import com.pico.spatial.ui.design.TextField
import com.pico.spatial.ui.design.TitleBar
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.flow.distinctUntilChanged
import kotlinx.coroutines.flow.map
import kotlinx.coroutines.launch
import kotlinx.coroutines.withContext
import persona.spacepro.R
import persona.spacepro.remote.HubScreenPage
import persona.spacepro.remote.ScreenKeysyms
import persona.spacepro.remote.ScreenPageEvent
import persona.spacepro.remote.ScreenPageEvents
import persona.spacepro.remote.ScreenPageScripts
import persona.spacepro.remote.ScreenPhase
import persona.spacepro.state.ClipboardPrepareResult
import persona.spacepro.state.RemoteScreenClipboardNote
import persona.spacepro.state.RemoteScreenClipboardSanitizer
import persona.spacepro.state.RemoteScreenDisplayInfo
import persona.spacepro.state.RemoteScreenEvalIdentity
import persona.spacepro.state.RemoteScreenEvalOutcome
import persona.spacepro.state.RemoteScreenEvalReducer
import persona.spacepro.state.RemoteScreenEvalSnapshot
import persona.spacepro.state.RemoteScreenShortcutAction
import persona.spacepro.state.RemoteScreenTarget
import persona.spacepro.state.RemoteScreenTransportSecurityResolver
import persona.spacepro.state.RemoteScreenViewportPolicy
import persona.spacepro.state.RemoteScreenViewportState
import persona.spacepro.state.SpatialAppController
import persona.spacepro.state.SpatialKeyboardShortcuts
import persona.spacepro.state.WorkspaceMode
import persona.spacepro.state.toRemoteScreenWindowSlice

/** Pure clamped zoom policy for comfortable 1.75 m spatial Remote Screen inspection (100%–300%). */
object RemoteScreenZoom {
    const val MIN = RemoteScreenViewportPolicy.MIN_ZOOM
    const val MAX = RemoteScreenViewportPolicy.MAX_ZOOM
    const val STEP = RemoteScreenViewportPolicy.ZOOM_STEP

    fun clamp(value: Float): Float = RemoteScreenViewportPolicy.clampZoom(value)
    fun zoomIn(current: Float): Float = RemoteScreenViewportPolicy.zoomIn(current)
    fun zoomOut(current: Float): Float = RemoteScreenViewportPolicy.zoomOut(current)
}

/**
 * Independent floating spatial Remote Screen / VNC WindowContainer (`persona_remote_screen_window`).
 * Renders live hub-relayed `/screen/<machine>` streams via the shared [PinnedHubTlsGate]
 * or a clearly scoped offline Demo spatial display preview.
 */
@Composable
fun RemoteScreenWindow(
    controller: SpatialAppController,
    boundMachineId: String? = null,
    bundleHubGen: Long? = null,
    bundleFocusEpoch: Long? = null,
    bundleLayoutVersion: Long? = null,
    bundleLaunchToken: Long? = null,
    enableV2OptionalTools: Boolean = false,
    modifier: Modifier = Modifier,
) {
    val initialSlice = remember(controller, boundMachineId, bundleFocusEpoch) {
        controller.state.value.toRemoteScreenWindowSlice(boundMachineId, bundleFocusEpoch)
    }
    val sliceFlow = remember(controller, boundMachineId, bundleFocusEpoch) {
        controller.state.map { it.toRemoteScreenWindowSlice(boundMachineId, bundleFocusEpoch) }.distinctUntilChanged()
    }
    val slice by sliceFlow.collectAsState(initial = initialSlice)
    val resolvedMachineId = slice.target?.machineId
    val palette = LocalSpatialPalette.current
    val hostContext = LocalContext.current
    // Bind this window to its originating hub generation (from the launch bundle, or the first
    // connected hub after cold start) so hub replacement with an identical machine ID never rebinds it.
    var boundHubGen by remember(controller, boundMachineId, bundleHubGen) {
        mutableStateOf(
            bundleHubGen?.takeIf { it > 0L }
                ?: if (initialSlice.workspaceMode != WorkspaceMode.Unpaired) initialSlice.hubGeneration else null,
        )
    }
    var boundFocusEpoch by remember(controller, boundMachineId, bundleHubGen, bundleFocusEpoch) {
        mutableStateOf(
            bundleFocusEpoch
                ?: if (initialSlice.workspaceMode != WorkspaceMode.Unpaired) initialSlice.remoteScreenFocusEpoch else null,
        )
    }
    if (boundHubGen == null && slice.workspaceMode != WorkspaceMode.Unpaired) {
        boundHubGen = slice.hubGeneration
    } else if (boundHubGen != null &&
        slice.workspaceMode == WorkspaceMode.Demo &&
        boundHubGen != slice.hubGeneration &&
        boundHubGen in slice.demoSessionGens
    ) {
        // Rebind seamlessly across in-place Demo language refreshes without allowing cross-hub rebinding.
        boundHubGen = slice.hubGeneration
    }
    if (boundFocusEpoch == null && slice.workspaceMode != WorkspaceMode.Unpaired) {
        boundFocusEpoch = slice.remoteScreenFocusEpoch
    }
    val hubMismatched = boundHubGen != null &&
        slice.workspaceMode != WorkspaceMode.Unpaired &&
        slice.hubGeneration != boundHubGen
    val focusExcluded = slice.focusExcluded ||
        (boundFocusEpoch != null && boundFocusEpoch!! < slice.remoteScreenFocusEpoch)
    val activeAttachGen = boundHubGen?.takeIf {
        it == slice.hubGeneration && slice.workspaceMode != WorkspaceMode.Unpaired && !focusExcluded
    }
    val stableMachineId = if (hubMismatched || focusExcluded) {
        boundMachineId
    } else {
        resolvedMachineId ?: boundMachineId
    }
    var attachedWindowId by remember(stableMachineId, activeAttachGen, boundFocusEpoch, bundleLayoutVersion, bundleLaunchToken, focusExcluded) {
        mutableStateOf<Long?>(null)
    }
    val windowInteractive = DetachedWindowLaunchGate.isInteractive(
        hubMismatched = hubMismatched,
        focusExcluded = focusExcluded,
        bundleLayoutVersion = bundleLayoutVersion,
        hasAttachTarget = stableMachineId != null && activeAttachGen != null,
        attachedWindowId = attachedWindowId,
    )
    val target = if (windowInteractive) slice.target else null
    val sessionScopeKey = boundHubGen to stableMachineId
    val reloadNonceBacking = remember(sessionScopeKey) { mutableIntStateOf(0) }
    val reloadNonceAtomic = remember(sessionScopeKey) { java.util.concurrent.atomic.AtomicInteger(0) }
    val page = remember(sessionScopeKey) { ScreenPageHandle() }
    val viewportState = remember(sessionScopeKey) { mutableStateOf(RemoteScreenViewportState()) }
    var viewport by viewportState
    val httpsLoadSucceededState = remember(sessionScopeKey) { mutableStateOf(false) }
    val mainFrameErrorState = remember(sessionScopeKey) { mutableStateOf(false) }
    val sslFailedState = remember(sessionScopeKey) { mutableStateOf(false) }
    val sslPinOverrideState = remember(sessionScopeKey) { mutableStateOf(false) }
    var reloadNonce by remember(sessionScopeKey) {
        object : MutableIntState {
            override var intValue: Int
                get() = reloadNonceBacking.intValue
                set(value) {
                    reloadNonceAtomic.set(value)
                    page.invalidatePending()
                    httpsLoadSucceededState.value = false
                    mainFrameErrorState.value = false
                    sslFailedState.value = false
                    sslPinOverrideState.value = false
                    viewportState.value = viewportState.value.clearTelemetryAndFeedbackForPhase(
                        phase = ScreenPhase.Unknown,
                        viewOnly = true,
                        demoMode = false,
                    )
                    reloadNonceBacking.intValue = value
                }
            override fun component1(): Int = intValue
            override fun component2(): (Int) -> Unit = { intValue = it }
        }
    }
    var zoom by remember(sessionScopeKey) {
        object : MutableFloatState {
            override var floatValue: Float
                get() = viewportState.value.zoom
                set(value) {
                    viewportState.value = viewportState.value.setZoom(value)
                }
            override fun component1(): Float = floatValue
            override fun component2(): (Float) -> Unit = { floatValue = it }
        }
    }
    var typing by remember(sessionScopeKey) { mutableStateOf(false) }
    val typedState = remember(sessionScopeKey) { mutableStateOf("") }
    var typed by typedState
    val liveTypedEditNonce = remember(sessionScopeKey) { java.util.concurrent.atomic.AtomicInteger(0) }
    val keysNoteState = remember(sessionScopeKey) { mutableStateOf<ScreenPageScripts.KeysNote?>(null) }
    var keysNote by keysNoteState
    val currentSessionScopeKey by rememberUpdatedState(sessionScopeKey)

    LaunchedEffect(focusExcluded, stableMachineId, boundFocusEpoch) {
        if (focusExcluded && stableMachineId != null) {
            controller.closeExcludedRemoteScreenWindowIfStale(
                context = hostContext,
                machineId = stableMachineId,
                excludedFocusEpoch = boundFocusEpoch,
            )
        }
    }

    val lastAttachedRef = remember(controller, stableMachineId, bundleLayoutVersion, bundleLaunchToken) {
        mutableStateOf<Pair<Long, Long>?>(null)
    }

    DisposableEffect(controller, stableMachineId, bundleLayoutVersion, bundleLaunchToken) {
        onDispose {
            val last = lastAttachedRef.value
            if (stableMachineId != null && last != null) {
                controller.detachRemoteScreenWindow(
                    machineId = stableMachineId,
                    expectedHubGen = last.first,
                    attachmentId = last.second,
                    finalContainerDispose = true,
                )
            } else if (stableMachineId != null && bundleLaunchToken != null) {
                controller.retireUnattachedRemoteScreenLaunch(
                    machineId = stableMachineId,
                    launchToken = bundleLaunchToken,
                )
            }
        }
    }

    DisposableEffect(stableMachineId, activeAttachGen, boundFocusEpoch, bundleLayoutVersion, bundleLaunchToken, focusExcluded) {
        val attachedId = if (stableMachineId != null && activeAttachGen != null && !focusExcluded) {
            controller.attachRemoteScreenWindow(
                machineId = stableMachineId,
                expectedHubGen = activeAttachGen,
                launchFocusEpoch = boundFocusEpoch,
                launchLayoutVersion = bundleLayoutVersion,
                launchToken = bundleLaunchToken,
            )
        } else {
            null
        }
        attachedWindowId = attachedId
        if (attachedId != null && activeAttachGen != null) {
            lastAttachedRef.value = activeAttachGen to attachedId
        }
        if (attachedId == null && stableMachineId != null && activeAttachGen != null && bundleLayoutVersion != null && !focusExcluded) {
            controller.closeRevokedRemoteScreenWindowIfStale(hostContext, stableMachineId)
        }
        onDispose {
            attachedWindowId = null
            if (stableMachineId != null && activeAttachGen != null && attachedId != null) {
                controller.detachRemoteScreenWindow(
                    machineId = stableMachineId,
                    expectedHubGen = activeAttachGen,
                    attachmentId = attachedId,
                )
            }
        }
    }

    LaunchedEffect(stableMachineId, activeAttachGen, boundFocusEpoch, windowInteractive, target == null, attachedWindowId, slice.remoteScreenRouteEpoch) {
        val attId = attachedWindowId
        if (windowInteractive && target == null && stableMachineId != null && activeAttachGen != null && attId != null) {
            controller.resetRemoteScreenPhase(
                machineId = stableMachineId,
                expectedHubGen = activeAttachGen,
                expectedFocusEpoch = boundFocusEpoch,
                attachmentId = attId,
                expectedRouteEpoch = slice.remoteScreenRouteEpoch,
            )
        }
    }

    // Track this individual window's own live WebView phase so an overlapping Live sibling never hides
    // this window's Reconnect button or falsely enables keyboard controls on a failed/closed stream.
    val activeRouteEpoch = slice.remoteScreenRouteEpoch
    val currentRouteEpoch by rememberUpdatedState(activeRouteEpoch)
    val currentAttachedWindowId by rememberUpdatedState(attachedWindowId)
    val localPhaseState = remember(
        sessionScopeKey,
        attachedWindowId,
        target?.hubUrl,
        target?.bearerToken,
        target?.hubFingerprint,
        activeRouteEpoch,
        reloadNonce,
    ) {
        mutableStateOf(ScreenPhase.Unknown)
    }
    var localPhase by localPhaseState
    val effectiveTarget = if (target != null && !target.demoMode) target.copy(phase = localPhase) else target
    val screenPhase = effectiveTarget?.phase
    val canType = effectiveTarget != null && !effectiveTarget.demoMode && !effectiveTarget.viewOnly
    val keysReachPage = effectiveTarget != null && !effectiveTarget.demoMode && !effectiveTarget.viewOnly && effectiveTarget.phase.takesKeys
    val canSendClipboard = effectiveTarget != null && SpatialRemoteScreenErgonomics.isLiveInputActive(effectiveTarget)
    val coroutineScope = rememberCoroutineScope()
    var pinState by remember(sessionScopeKey, activeRouteEpoch, reloadNonce, target?.hubUrl, target?.hubFingerprint) {
        mutableStateOf<HubWebPinState?>(null)
    }
    var httpsLoadSucceeded by httpsLoadSucceededState
    var mainFrameError by mainFrameErrorState
    var sslFailed by sslFailedState
    var sslPinOverride by sslPinOverrideState
    LaunchedEffect(sessionScopeKey, activeRouteEpoch, reloadNonce, target?.hubUrl, target?.hubFingerprint) {
        httpsLoadSucceededState.value = false
        mainFrameErrorState.value = false
        sslFailedState.value = false
        sslPinOverrideState.value = false
    }
    val currentBoundHubGen by rememberUpdatedState(boundHubGen)
    val currentStableMachineId by rememberUpdatedState(stableMachineId)
    val currentRouteEpochSnapshot by rememberUpdatedState(activeRouteEpoch)
    val currentAttachedIdSnapshot by rememberUpdatedState(attachedWindowId)
    val currentEnableV2OptionalTools by rememberUpdatedState(enableV2OptionalTools)
    val clipboardEpochAtomic = remember(sessionScopeKey) { java.util.concurrent.atomic.AtomicLong(0L) }

    fun currentEvalIdentity(): RemoteScreenEvalIdentity = RemoteScreenEvalIdentity(
        hubGeneration = currentBoundHubGen,
        machineId = currentStableMachineId,
        routeEpoch = currentRouteEpochSnapshot,
        reloadNonce = reloadNonceAtomic.get(),
        attachedWindowId = currentAttachedIdSnapshot,
        webViewToken = page.activeToken,
    )

    fun currentEvalSnapshot(): RemoteScreenEvalSnapshot {
        // Read live controller state and local phase directly so post-dispatch control revocation
        // takes effect immediately without waiting for recomposition.
        val liveSlice = controller.state.value.toRemoteScreenWindowSlice(boundMachineId, boundFocusEpoch)
        val liveHubMismatched = boundHubGen != null &&
            liveSlice.workspaceMode != WorkspaceMode.Unpaired &&
            liveSlice.hubGeneration != boundHubGen
        val liveFocusExcluded = liveSlice.focusExcluded ||
            (boundFocusEpoch != null && boundFocusEpoch!! < liveSlice.remoteScreenFocusEpoch)
        val liveAttachedId = currentAttachedIdSnapshot
        val liveInteractive = DetachedWindowLaunchGate.isInteractive(
            hubMismatched = liveHubMismatched,
            focusExcluded = liveFocusExcluded,
            bundleLayoutVersion = bundleLayoutVersion,
            hasAttachTarget = currentStableMachineId != null && boundHubGen != null && !liveHubMismatched && !liveFocusExcluded,
            attachedWindowId = liveAttachedId,
        )
        val liveTarget = if (liveInteractive) liveSlice.target else null
        val resolvedPhase = when {
            liveTarget == null -> ScreenPhase.Unknown
            liveTarget.demoMode -> liveTarget.phase
            else -> localPhaseState.value
        }
        return RemoteScreenEvalSnapshot(
            identity = RemoteScreenEvalIdentity(
                hubGeneration = if (liveSlice.workspaceMode != WorkspaceMode.Unpaired) liveSlice.hubGeneration else currentBoundHubGen,
                machineId = liveTarget?.machineId,
                routeEpoch = liveSlice.remoteScreenRouteEpoch,
                reloadNonce = reloadNonceAtomic.get(),
                attachedWindowId = liveAttachedId,
                webViewToken = page.activeToken,
            ),
            phase = resolvedPhase,
            viewOnly = liveTarget?.viewOnly ?: true,
            demoMode = liveTarget?.demoMode ?: false,
            draftText = typedState.value,
            draftEditNonce = liveTypedEditNonce.get(),
            keysNote = keysNoteState.value,
            viewport = viewportState.value,
            optionalToolsEnabled = currentEnableV2OptionalTools,
            clipboardEpoch = clipboardEpochAtomic.get(),
        )
    }

    LaunchedEffect(sessionScopeKey, enableV2OptionalTools) {
        if (!enableV2OptionalTools) {
            clipboardEpochAtomic.incrementAndGet()
            val cur = viewportState.value
            val primaryId = (cur.displays.firstOrNull { it.isPrimary } ?: cur.displays.first()).id
            viewportState.value = cur.copy(
                panModeEnabled = false,
                diagnosticsVisible = false,
                clipboardNote = null,
                selectedDisplayId = primaryId,
                panX = if (cur.selectedDisplayId != primaryId) 0f else cur.panX,
                panY = if (cur.selectedDisplayId != primaryId) 0f else cur.panY,
            ).normalize()
        }
    }
    LaunchedEffect(sessionScopeKey, screenPhase) {
        if (screenPhase != null) keysNote = ScreenPageScripts.keysNoteAfterPhase(keysNote, screenPhase)
    }
    LaunchedEffect(sessionScopeKey, effectiveTarget?.demoMode, effectiveTarget?.machineName) {
        val t = effectiveTarget ?: return@LaunchedEffect
        val expectedDisplays = RemoteScreenViewportPolicy.displaysForTarget(t.demoMode, t.machineName)
        viewport = viewport.withDisplays(expectedDisplays)
    }
    LaunchedEffect(sessionScopeKey, screenPhase, effectiveTarget?.viewOnly, effectiveTarget?.demoMode) {
        val t = effectiveTarget ?: return@LaunchedEffect
        viewport = viewport.clearTelemetryAndFeedbackForPhase(
            phase = t.phase,
            viewOnly = t.viewOnly,
            demoMode = t.demoMode,
            optionalToolsEnabled = currentEnableV2OptionalTools,
        )
    }
    val sendTyped: () -> Unit = {
        val text = typedState.value
        val capturedIdentity = currentEvalIdentity()
        val capturedNonce = liveTypedEditNonce.get()
        if (text.isNotEmpty() && keysReachPage) {
            val startedMs = SystemClock.elapsedRealtime()
            page.evaluate(ScreenPageScripts.sendKeys(ScreenKeysyms.ofText(text, enter = true))) { result ->
                val rttMs = (SystemClock.elapsedRealtime() - startedMs).coerceAtLeast(0L)
                val before = currentEvalSnapshot()
                val next = RemoteScreenEvalReducer.apply(
                    current = before,
                    outcome = RemoteScreenEvalOutcome.Typed(
                        capturedIdentity = capturedIdentity,
                        capturedDraftNonce = capturedNonce,
                        sentText = text,
                        rawResult = result,
                        rttMs = rttMs,
                    ),
                )
                if (next !== before) {
                    if (next.draftText != before.draftText) {
                        typedState.value = next.draftText
                    }
                    if (next.keysNote != before.keysNote) {
                        keysNoteState.value = next.keysNote
                    }
                    if (next.viewport != before.viewport) {
                        viewportState.value = next.viewport
                    }
                }
            }
        }
    }
    val pressChord: (Int) -> Unit = { keysym ->
        val capturedIdentity = currentEvalIdentity()
        if (keysReachPage) {
            val modifiers = if (ScreenKeysyms.isStandaloneKey(keysym)) {
                IntArray(0)
            } else {
                intArrayOf(ScreenKeysyms.shortcutModifier(effectiveTarget.os))
            }
            val startedMs = SystemClock.elapsedRealtime()
            page.evaluate(ScreenPageScripts.pressKey(keysym, modifiers)) { result ->
                val rttMs = (SystemClock.elapsedRealtime() - startedMs).coerceAtLeast(0L)
                val before = currentEvalSnapshot()
                val next = RemoteScreenEvalReducer.apply(
                    current = before,
                    outcome = RemoteScreenEvalOutcome.Chord(
                        capturedIdentity = capturedIdentity,
                        rawResult = result,
                        rttMs = rttMs,
                    ),
                )
                if (next !== before) {
                    if (next.keysNote != before.keysNote) {
                        keysNoteState.value = next.keysNote
                    }
                    if (next.viewport != before.viewport) {
                        viewportState.value = next.viewport
                    }
                }
            }
        }
    }
    val sendClipboard: () -> Unit = {
        val t = effectiveTarget
        val capturedIdentity = currentEvalIdentity()
        val capturedClipboardEpoch = clipboardEpochAtomic.get()
        if (t == null || !SpatialRemoteScreenErgonomics.isLiveInputActive(t)) {
            viewport = viewport.withClipboardNote(RemoteScreenClipboardNote.BlockedNotLive)
        } else {
            val appContext = hostContext.applicationContext
            coroutineScope.launch {
                val prep = withContext(Dispatchers.IO) {
                    var readFailed = false
                    var unsupportedType = false
                    var tooLarge = false
                    var rawText: String? = null
                    try {
                        val cm = appContext.getSystemService(Context.CLIPBOARD_SERVICE) as? ClipboardManager
                        val clip = cm?.primaryClip
                        val desc = clip?.description
                        if (clip == null || clip.itemCount == 0) {
                            rawText = null
                        } else if (desc == null || !desc.hasMimeType(ClipDescription.MIMETYPE_TEXT_PLAIN)) {
                            unsupportedType = true
                        } else {
                            val itemText = clip.getItemAt(0).text
                            when {
                                itemText == null -> unsupportedType = true
                                itemText.length > RemoteScreenViewportPolicy.MAX_CLIPBOARD_ACQUIRE_CHARS -> tooLarge = true
                                else -> rawText = itemText.toString()
                            }
                        }
                    } catch (_: SecurityException) {
                        readFailed = true
                    }
                    when {
                        readFailed -> ClipboardPrepareResult.Rejected(RemoteScreenClipboardNote.ReadFailed)
                        unsupportedType -> ClipboardPrepareResult.Rejected(RemoteScreenClipboardNote.UnsupportedType)
                        tooLarge -> ClipboardPrepareResult.Rejected(RemoteScreenClipboardNote.TooLarge)
                        else -> RemoteScreenClipboardSanitizer.prepare(rawText)
                    }
                }
                val snapNow = currentEvalSnapshot()
                if (!capturedIdentity.matches(snapNow.identity) ||
                    !snapNow.canSendClipboard ||
                    capturedClipboardEpoch != snapNow.clipboardEpoch
                ) {
                    return@launch
                }
                when (prep) {
                    is ClipboardPrepareResult.Rejected -> {
                        viewportState.value = snapNow.viewport.withClipboardNote(prep.reason)
                    }
                    is ClipboardPrepareResult.Ready -> {
                        val startedMs = SystemClock.elapsedRealtime()
                        page.evaluate(ScreenPageScripts.sendKeys(ScreenKeysyms.ofText(prep.payload.text, enter = false))) { result ->
                            val rttMs = (SystemClock.elapsedRealtime() - startedMs).coerceAtLeast(0L)
                            val before = currentEvalSnapshot()
                            val next = RemoteScreenEvalReducer.apply(
                                current = before,
                                outcome = RemoteScreenEvalOutcome.Clipboard(
                                    capturedIdentity = capturedIdentity,
                                    prepared = prep.payload,
                                    rawResult = result,
                                    rttMs = rttMs,
                                    capturedClipboardEpoch = capturedClipboardEpoch,
                                ),
                            )
                            if (next !== before && next.viewport != before.viewport) {
                                viewportState.value = next.viewport
                            }
                        }
                    }
                }
            }
        }
    }
    val probeBridgeRtt: () -> Unit = {
        val t = effectiveTarget
        val capturedIdentity = currentEvalIdentity()
        if (t != null && !t.demoMode && t.phase == ScreenPhase.Live) {
            val startedMs = SystemClock.elapsedRealtime()
            page.evaluate(ScreenPageScripts.probeBridge()) { result ->
                val rttMs = (SystemClock.elapsedRealtime() - startedMs).coerceAtLeast(0L)
                val before = currentEvalSnapshot()
                val next = RemoteScreenEvalReducer.apply(
                    current = before,
                    outcome = RemoteScreenEvalOutcome.BridgeProbe(
                        capturedIdentity = capturedIdentity,
                        rawResult = result,
                        rttMs = rttMs,
                    ),
                )
                if (next !== before && next.viewport != before.viewport) {
                    viewportState.value = next.viewport
                }
            }
        }
    }

    Column(
        modifier = modifier
            .fillMaxSize()
            .adaptiveGlassSurface(fill = palette.windowGlass, rim = palette.rimLight, radius = SpatialTokens.WindowRadius)
            .onPreviewKeyEvent { event ->
                if (event.type != KeyEventType.KeyDown) return@onPreviewKeyEvent false
                val native = event.nativeKeyEvent
                val action = SpatialKeyboardShortcuts.resolveRemoteScreen(
                    keyCode = native.keyCode,
                    metaPressed = native.isMetaPressed,
                    ctrlPressed = native.isCtrlPressed,
                    altPressed = native.isAltPressed,
                    typingBarOpen = typing,
                ) ?: return@onPreviewKeyEvent false
                when (action) {
                    RemoteScreenShortcutAction.ZoomIn -> viewport = viewport.zoomIn()
                    RemoteScreenShortcutAction.ZoomOut -> viewport = viewport.zoomOut()
                    RemoteScreenShortcutAction.ZoomReset -> viewport = viewport.resetView()
                    RemoteScreenShortcutAction.Reload -> {
                        keysNote = null
                        localPhase = ScreenPhase.Unknown
                        val attId = attachedWindowId
                        if (windowInteractive && effectiveTarget != null && activeAttachGen != null && attId != null) {
                            controller.resetRemoteScreenPhase(
                                machineId = effectiveTarget.machineId,
                                expectedHubGen = activeAttachGen,
                                expectedFocusEpoch = boundFocusEpoch,
                                attachmentId = attId,
                                expectedRouteEpoch = activeRouteEpoch,
                            )
                        }
                        reloadNonce++
                    }
                    RemoteScreenShortcutAction.DismissTopLayer -> typing = false
                }
                true
            },
        verticalArrangement = Arrangement.spacedBy(SpatialTokens.GapMin),
    ) {
        TitleBar(
            title = {
                Text(
                    text = if (target != null) {
                        stringResource(R.string.spacepro_remote_screen_title, target.machineName)
                    } else {
                        stringResource(R.string.spacepro_open_remote_screen)
                    },
                    style = spatialTitleStyle(),
                    maxLines = 1,
                )
            },
            trailingActions = {
                if (effectiveTarget != null) {
                    Row(
                        horizontalArrangement = Arrangement.spacedBy(SpatialTokens.GapMin),
                        verticalAlignment = Alignment.CenterVertically,
                    ) {
                        val phaseWords = if (effectiveTarget.demoMode) null else phaseWordsRes(effectiveTarget.phase)
                        if (phaseWords != null) {
                            Text(
                                text = stringResource(phaseWords),
                                style = spatialMetaStyle(),
                                color = PicoTheme.colorScheme.labelSecondary,
                                maxLines = 1,
                            )
                        }
                        val secondaryColors = ButtonDefaults.buttonColors(
                            containerColor = palette.controlFill,
                            contentColor = palette.primaryInk,
                        )
                        if (!effectiveTarget.demoMode) {
                            Button(
                                onClick = { zoom = RemoteScreenZoom.zoomOut(zoom) },
                                enabled = zoom > RemoteScreenZoom.MIN,
                                size = ButtonDefaults.Regular,
                                modifier = Modifier.spatialCompactHitTarget(),
                                colors = secondaryColors,
                            ) { Text(text = "−", style = spatialBodyStyle(), maxLines = 1) }
                            Button(
                                onClick = { zoom = RemoteScreenZoom.MIN },
                                enabled = zoom != RemoteScreenZoom.MIN || viewport.hasPanOffset,
                                size = ButtonDefaults.Regular,
                                modifier = Modifier.spatialCompactHitTarget(),
                                colors = secondaryColors,
                            ) { Text(text = "${(zoom * 100).toInt()}%", style = spatialMetaStyle(), maxLines = 1) }
                            Button(
                                onClick = { zoom = RemoteScreenZoom.zoomIn(zoom) },
                                enabled = zoom < RemoteScreenZoom.MAX,
                                size = ButtonDefaults.Regular,
                                modifier = Modifier.spatialCompactHitTarget(),
                                colors = secondaryColors,
                            ) { Text(text = "+", style = spatialBodyStyle(), maxLines = 1) }
                        }
                        Button(
                            onClick = {
                                activeAttachGen?.let { gen ->
                                    controller.focusComputerAgents(effectiveTarget.machineId, expectedHubGen = gen)
                                }
                            },
                            size = ButtonDefaults.Regular,
                            modifier = Modifier.spatialCompactHitTarget(),
                            colors = secondaryColors,
                            leadingIcon = { SpatialLeadingIcon(R.drawable.ic_spacepro_agents) },
                        ) {
                            Text(text = stringResource(R.string.spacepro_remote_screen_sessions), style = spatialMetaStyle(), maxLines = 1)
                        }
                        if (canType) {
                            Button(
                                onClick = {
                                    typing = !typing
                                    if (!typing) page.refocus()
                                },
                                size = ButtonDefaults.Regular,
                                modifier = Modifier.spatialHitTarget(),
                                leadingIcon = { SpatialLeadingIcon(R.drawable.ic_spacepro_keyboard) },
                            ) {
                                Text(text = stringResource(R.string.spacepro_remote_screen_type), style = spatialBodyStyle(), maxLines = 1)
                            }
                        }
                        Button(
                            onClick = {
                                activeAttachGen?.let { gen ->
                                    controller.toggleRemoteScreenViewOnly(effectiveTarget.machineId, expectedHubGen = gen)
                                }
                            },
                            size = ButtonDefaults.Regular,
                            modifier = Modifier.spatialHitTarget(),
                            colors = ButtonDefaults.buttonColors(
                                containerColor = if (effectiveTarget.viewOnly) PicoTheme.colorScheme.fillSecondary else PicoTheme.colorScheme.fillPrimary,
                                contentColor = if (effectiveTarget.viewOnly) PicoTheme.colorScheme.labelPrimary else PicoTheme.colorScheme.labelPrimaryLight,
                            ),
                        ) {
                            Text(
                                text = stringResource(
                                    if (effectiveTarget.viewOnly) R.string.spacepro_remote_screen_view_only
                                    else R.string.spacepro_remote_screen_control,
                                ),
                                style = spatialBodyStyle(),
                                maxLines = 1,
                            )
                        }
                        if (!effectiveTarget.demoMode && effectiveTarget.phase.offersReconnect) {
                            Button(
                                onClick = {
                                    keysNote = null
                                    localPhase = ScreenPhase.Unknown
                                    val attId = attachedWindowId
                                    if (windowInteractive && activeAttachGen != null && attId != null) {
                                        controller.setRemoteScreenPhase(
                                            machineId = effectiveTarget.machineId,
                                            phase = ScreenPhase.Unknown,
                                            expectedHubGen = activeAttachGen,
                                            expectedFocusEpoch = boundFocusEpoch,
                                            attachmentId = attId,
                                            expectedRouteEpoch = activeRouteEpoch,
                                        )
                                    }
                                    reloadNonce++
                                },
                                size = ButtonDefaults.Regular,
                                modifier = Modifier.spatialHitTarget(),
                                leadingIcon = { SpatialLeadingIcon(R.drawable.ic_spacepro_refresh) },
                            ) {
                                Text(text = stringResource(R.string.spacepro_remote_screen_reconnect), style = spatialBodyStyle(), maxLines = 1)
                            }
                        }
                    }
                }
            },
        )

        if (effectiveTarget == null) {
            Box(modifier = Modifier.weight(1f).fillMaxWidth().padding(32.dp), contentAlignment = Alignment.Center) {
                Text(
                    text = stringResource(
                        when {
                            hubMismatched -> R.string.spacepro_remote_screen_empty
                            slice.screenShareOff -> R.string.spacepro_remote_screen_module_off
                            slice.boundMachineOffline -> R.string.spacepro_remote_screen_offline_machine
                            boundMachineId == null || !slice.hasCredentials -> R.string.spacepro_remote_screen_empty
                            slice.machinesEmpty -> R.string.spacepro_remote_screen_waiting_machine
                            else -> R.string.spacepro_remote_screen_unknown_machine
                        },
                    ),
                    style = spatialBodyStyle(),
                    color = PicoTheme.colorScheme.labelSecondary,
                )
            }
            return
        }

        RemoteScreenErgonomicsStrip(
            target = effectiveTarget,
            zoom = viewport.zoom,
            onSelectZoom = { viewport = viewport.setZoom(it) },
            enableV2OptionalTools = enableV2OptionalTools,
            panModeEnabled = viewport.panModeEnabled,
            onTogglePanMode = { viewport = viewport.setPanMode(it) },
            hasPanOffset = viewport.hasPanOffset,
            onResetView = { viewport = viewport.resetView() },
            displays = viewport.displays,
            selectedDisplayId = viewport.selectedDisplayId,
            onSelectDisplay = { viewport = viewport.selectDisplay(it) },
            onSendClipboard = if (!effectiveTarget.demoMode) sendClipboard else null,
            canSendClipboard = canSendClipboard,
            clipboardNote = viewport.clipboardNote,
            diagnosticsVisible = viewport.diagnosticsVisible,
            onToggleDiagnostics = { viewport = viewport.toggleDiagnostics() },
            modifier = Modifier.padding(horizontal = SpatialTokens.WindowContentInset),
        )

        if (canType && typing) {
            RemoteScreenTypeBar(
                typed = typed,
                keysNote = keysNote,
                keysReachPage = keysReachPage,
                onTypedChange = {
                    typed = it
                    liveTypedEditNonce.incrementAndGet()
                },
                onSend = sendTyped,
                onChord = pressChord,
                usesCtrl = ScreenKeysyms.shortcutModifier(effectiveTarget.os) == ScreenKeysyms.CONTROL_L,
                modifier = Modifier.fillMaxWidth().padding(horizontal = SpatialTokens.WindowContentInset),
            )
        }

        Box(
            modifier = Modifier
                .weight(1f)
                .fillMaxWidth()
                .padding(
                    start = SpatialTokens.WindowContentInset,
                    end = SpatialTokens.WindowContentInset,
                    bottom = SpatialTokens.WindowContentInset,
                )
                .clip(RoundedCornerShape(SpatialTokens.CardRadius))
                .onSizeChanged { size ->
                    viewport = viewport.setViewportSize(size.width.toFloat(), size.height.toFloat())
                },
        ) {
            val currentViewport = viewport
            val hubUrl = effectiveTarget.hubUrl
            val bearer = effectiveTarget.bearerToken
            // Content layer holds the single gesture owner so the sibling Diagnostics HUD stays clickable
            // and never triggers viewport pan while panModeEnabled is active.
            Box(
                modifier = Modifier
                    .fillMaxSize()
                    .pointerInput(sessionScopeKey) {
                        awaitEachGesture {
                            var mode = ViewportGestureMode.Idle
                            var lastSinglePos: androidx.compose.ui.geometry.Offset? = null
                            while (true) {
                                val event = awaitPointerEvent(PointerEventPass.Initial)
                                val pressed = event.changes.filter { it.pressed }
                                if (pressed.isEmpty()) {
                                    if (mode == ViewportGestureMode.Pinch || mode == ViewportGestureMode.Pan) {
                                        event.changes.forEach { it.consume() }
                                    }
                                    break
                                }
                                if (pressed.size >= 2) {
                                    if (mode == ViewportGestureMode.SinglePointerWebView) {
                                        page.cancelActiveTouch()
                                    }
                                    mode = ViewportGestureMode.Pinch
                                    val zoomChange = event.calculateZoom()
                                    val panChange = event.calculatePan()
                                    if (zoomChange != 1f || panChange.x != 0f || panChange.y != 0f) {
                                        viewportState.value = viewportState.value.applyPinch(zoomChange, panChange.x, panChange.y)
                                    }
                                    event.changes.forEach { it.consume() }
                                    lastSinglePos = null
                                } else {
                                    val pointer = pressed.first()
                                    when (mode) {
                                        ViewportGestureMode.Pinch -> {
                                            event.changes.forEach { it.consume() }
                                        }
                                        ViewportGestureMode.Pan -> {
                                            if (currentEnableV2OptionalTools && viewportState.value.panModeEnabled) {
                                                val prev = lastSinglePos
                                                if (prev != null) {
                                                    val delta = pointer.position - prev
                                                    if (delta.x != 0f || delta.y != 0f) {
                                                        viewportState.value = viewportState.value.applyPanDelta(delta.x, delta.y)
                                                    }
                                                }
                                                lastSinglePos = pointer.position
                                            } else {
                                                lastSinglePos = null
                                            }
                                            event.changes.forEach { it.consume() }
                                        }
                                        ViewportGestureMode.Idle -> {
                                            val snap = viewportState.value
                                            if (currentEnableV2OptionalTools && snap.panModeEnabled && snap.isZoomed) {
                                                mode = ViewportGestureMode.Pan
                                                lastSinglePos = pointer.position
                                                event.changes.forEach { it.consume() }
                                            } else {
                                                mode = ViewportGestureMode.SinglePointerWebView
                                            }
                                        }
                                        ViewportGestureMode.SinglePointerWebView -> {
                                            if (pointer.positionChanged()) {
                                                lastSinglePos = pointer.position
                                            }
                                        }
                                    }
                                }
                            }
                        }
                    },
            ) {
                if (!effectiveTarget.demoMode && !hubUrl.isNullOrBlank() && !bearer.isNullOrBlank()) {
                    // Key the authenticated WebView subtree and bootstrap handoff by activeRouteEpoch so
                    // even a rapid A -> B -> A route bounce destroys the prior WebView/bridge and binds
                    // a fresh instance to the new route epoch.
                    key(activeRouteEpoch) {
                        PinnedHubTlsGate(
                            hubUrl = hubUrl,
                            hubFingerprint = effectiveTarget.hubFingerprint,
                            systemTrusted = effectiveTarget.systemTrusted,
                            reloadNonce = reloadNonce,
                            checkingTextRes = R.string.spacepro_connecting_badge,
                            onPinStateChanged = { nextPin -> pinState = nextPin },
                            modifier = Modifier.fillMaxSize(),
                        ) { webViewHubUrl, effectivePin ->
                            // Keep the active authenticated stream identity independent of display-name renames so
                            // authoritative machine renames update the native title without rebuilding the live WebView.
                            val streamUrl = remember(webViewHubUrl, effectiveTarget.machineId, activeRouteEpoch, reloadNonce) {
                                HubScreenPage.url(
                                    hubBaseUrl = webViewHubUrl,
                                    machineId = effectiveTarget.machineId,
                                    machineName = effectiveTarget.machineName,
                                    reload = reloadNonce,
                                )
                            }
                            var handoff by remember(webViewHubUrl, bearer, streamUrl, activeRouteEpoch, reloadNonce) {
                                mutableStateOf<WebViewBootstrapHandoff?>(null)
                            }
                            var handoffFailed by remember(webViewHubUrl, bearer, streamUrl, activeRouteEpoch, reloadNonce) {
                                mutableStateOf(false)
                            }
                            LaunchedEffect(hubUrl, webViewHubUrl, bearer, streamUrl, activeRouteEpoch, reloadNonce) {
                                handoff = null
                                handoffFailed = false
                                val session = withContext(Dispatchers.IO) {
                                    controller.prepareWebViewSession(
                                        hubUrl = hubUrl,
                                        fallbackToken = bearer,
                                        forceRefresh = reloadNonce > 0,
                                    )
                                }
                                val created = session?.let { WebViewBootstrapHandoff.create(webViewHubUrl, streamUrl, it) }
                                if (created == null) {
                                    handoffFailed = true
                                } else {
                                    handoff = created
                                }
                            }
                            val activeHandoff = handoff
                            when {
                                handoffFailed -> Box(
                                    modifier = Modifier
                                        .fillMaxSize()
                                        .readingSurface(fill = palette.canvasSurface)
                                        .padding(SpatialTokens.WindowContentInset),
                                    contentAlignment = Alignment.Center,
                                ) {
                                    Text(
                                        text = stringResource(R.string.spacepro_remote_screen_pin_failed),
                                        style = spatialBodyStyle(),
                                        color = palette.dangerAccent,
                                    )
                                }
                                activeHandoff == null -> Box(
                                    modifier = Modifier
                                        .fillMaxSize()
                                        .readingSurface(fill = palette.canvasSurface)
                                        .padding(SpatialTokens.WindowContentInset),
                                    contentAlignment = Alignment.Center,
                                ) {
                                    Text(
                                        text = stringResource(R.string.spacepro_connecting_badge),
                                        style = spatialBodyStyle(),
                                        color = PicoTheme.colorScheme.labelSecondary,
                                    )
                                }
                                else -> HubRemoteScreenWebView(
                                    allowedHubUrl = webViewHubUrl,
                                    bootstrap = activeHandoff,
                                    viewOnly = effectiveTarget.viewOnly,
                                    phaseTakesKeys = effectiveTarget.phase.takesKeys,
                                    hubFingerprint = effectivePin,
                                    routeEpoch = activeRouteEpoch,
                                    reloadNonce = reloadNonce,
                                    page = page,
                                    onHttpsPageVerified = {
                                        if (!sslFailed && !mainFrameError) httpsLoadSucceeded = true
                                    },
                                    onMainFrameError = {
                                        httpsLoadSucceeded = false
                                        mainFrameError = true
                                    },
                                    onSslPinOverride = {
                                        sslPinOverride = true
                                    },
                                    onSslErrorRejected = {
                                        httpsLoadSucceeded = false
                                        sslFailed = true
                                    },
                                    onPhase = { phase, callbackNonce ->
                                        val attId = attachedWindowId
                                        if (windowInteractive &&
                                            currentSessionScopeKey == sessionScopeKey &&
                                            currentRouteEpoch == activeRouteEpoch &&
                                            reloadNonceAtomic.get() == callbackNonce &&
                                            currentAttachedWindowId == attId &&
                                            activeAttachGen != null &&
                                            attId != null
                                        ) {
                                            localPhase = phase
                                            controller.setRemoteScreenPhase(
                                                machineId = effectiveTarget.machineId,
                                                phase = phase,
                                                expectedHubGen = activeAttachGen,
                                                expectedFocusEpoch = boundFocusEpoch,
                                                attachmentId = attId,
                                                expectedRouteEpoch = activeRouteEpoch,
                                            )
                                        }
                                    },
                                    modifier = Modifier
                                        .fillMaxSize()
                                        .graphicsLayer {
                                            scaleX = currentViewport.zoom
                                            scaleY = currentViewport.zoom
                                            translationX = currentViewport.panX
                                            translationY = currentViewport.panY
                                        },
                                )
                            }
                        }
                    }
                } else {
                    DemoRemoteScreenCanvas(
                        target = effectiveTarget,
                        display = if (enableV2OptionalTools) currentViewport.activeDisplay else null,
                        modifier = Modifier
                            .fillMaxSize()
                            .graphicsLayer {
                                scaleX = currentViewport.zoom
                                scaleY = currentViewport.zoom
                                translationX = currentViewport.panX
                                translationY = currentViewport.panY
                            },
                    )
                }
            }
            if (enableV2OptionalTools && currentViewport.diagnosticsVisible) {
                val transportSecurity = RemoteScreenTransportSecurityResolver.resolve(
                    hubUrl = effectiveTarget.hubUrl,
                    hubFingerprint = effectiveTarget.hubFingerprint,
                    systemTrusted = effectiveTarget.systemTrusted,
                    verificationPhase = pinState?.name,
                    httpsLoadSucceeded = httpsLoadSucceeded,
                    mainFrameError = mainFrameError,
                    sslFailed = sslFailed,
                    sslPinOverride = sslPinOverride,
                )
                RemoteScreenDiagnosticsOverlay(
                    target = effectiveTarget,
                    viewport = currentViewport,
                    transportSecurity = transportSecurity,
                    onProbeBridgeRtt = if (!effectiveTarget.demoMode) probeBridgeRtt else null,
                    modifier = Modifier
                        .align(Alignment.TopEnd)
                        .padding(SpatialTokens.GapCozy),
                )
            }
        }
    }
}

private fun phaseWordsRes(phase: ScreenPhase): Int? = when (phase) {
    ScreenPhase.Checking, ScreenPhase.Connecting -> R.string.spacepro_remote_screen_phase_connecting
    ScreenPhase.SignIn -> R.string.spacepro_remote_screen_phase_signin
    ScreenPhase.Live -> R.string.spacepro_remote_screen_phase_live
    ScreenPhase.Closed -> R.string.spacepro_remote_screen_phase_closed
    ScreenPhase.Blocked -> R.string.spacepro_remote_screen_phase_blocked
    ScreenPhase.Unknown -> null
}

@OptIn(ExperimentalLayoutApi::class)
@Composable
private fun RemoteScreenTypeBar(
    typed: String,
    keysNote: ScreenPageScripts.KeysNote?,
    keysReachPage: Boolean,
    onTypedChange: (String) -> Unit,
    onSend: () -> Unit,
    onChord: (Int) -> Unit,
    usesCtrl: Boolean,
    modifier: Modifier = Modifier,
) {
    val palette = LocalSpatialPalette.current
    Column(modifier = modifier, verticalArrangement = Arrangement.spacedBy(SpatialTokens.GapMin)) {
        Row(
            modifier = Modifier.fillMaxWidth(),
            verticalAlignment = Alignment.CenterVertically,
            horizontalArrangement = Arrangement.spacedBy(SpatialTokens.GapMin),
        ) {
            TextField(
                value = typed,
                onValueChange = onTypedChange,
                modifier = Modifier.weight(1f).defaultMinSize(minHeight = SpatialTokens.HitMin),
                placeholder = { Text(text = stringResource(R.string.spacepro_remote_screen_type_hint), style = spatialMetaStyle()) },
                singleLine = true,
                keyboardOptions = KeyboardOptions(imeAction = ImeAction.Send),
                keyboardActions = KeyboardActions(onSend = { onSend() }),
            )
            Button(
                onClick = onSend,
                enabled = typed.isNotEmpty() && keysReachPage,
                size = ButtonDefaults.Regular,
                modifier = Modifier.spatialHitTarget(),
                colors = ButtonDefaults.buttonColors(
                    containerColor = PicoTheme.colorScheme.fillPrimary,
                    contentColor = PicoTheme.colorScheme.labelPrimaryLight,
                ),
                leadingIcon = { SpatialLeadingIcon(R.drawable.ic_spacepro_send) },
            ) {
                Text(text = stringResource(R.string.spacepro_remote_screen_send), style = spatialBodyStyle(), maxLines = 1)
            }
        }
        FlowRow(
            horizontalArrangement = Arrangement.spacedBy(SpatialTokens.GapCozy),
            verticalArrangement = Arrangement.spacedBy(SpatialTokens.GapCozy),
        ) {
            val copyLabel = if (usesCtrl) R.string.spacepro_remote_screen_key_ctrl_c else R.string.spacepro_remote_screen_key_cmd_c
            val pasteLabel = if (usesCtrl) R.string.spacepro_remote_screen_key_ctrl_v else R.string.spacepro_remote_screen_key_cmd_v
            val undoLabel = if (usesCtrl) R.string.spacepro_remote_screen_key_ctrl_z else R.string.spacepro_remote_screen_key_cmd_z
            ChordButton(copyLabel, keysReachPage) { onChord('c'.code) }
            ChordButton(pasteLabel, keysReachPage) { onChord('v'.code) }
            ChordButton(undoLabel, keysReachPage) { onChord('z'.code) }
            ChordButton(R.string.spacepro_key_esc, keysReachPage) { onChord(ScreenKeysyms.ESCAPE) }
            ChordButton(R.string.spacepro_key_tab, keysReachPage) { onChord(ScreenKeysyms.TAB) }
            ChordButton(R.string.spacepro_remote_screen_key_left, keysReachPage) { onChord(ScreenKeysyms.LEFT) }
            ChordButton(R.string.spacepro_remote_screen_key_up, keysReachPage) { onChord(ScreenKeysyms.UP) }
            ChordButton(R.string.spacepro_remote_screen_key_down, keysReachPage) { onChord(ScreenKeysyms.DOWN) }
            ChordButton(R.string.spacepro_remote_screen_key_right, keysReachPage) { onChord(ScreenKeysyms.RIGHT) }
            if (keysNote != null) {
                Text(
                    text = stringResource(
                        when (keysNote) {
                            ScreenPageScripts.KeysNote.HubTooOld -> R.string.spacepro_remote_screen_hub_too_old
                            ScreenPageScripts.KeysNote.TextKept -> R.string.spacepro_remote_screen_type_not_ready
                            ScreenPageScripts.KeysNote.TryAgain -> R.string.spacepro_remote_screen_keys_not_ready
                        },
                    ),
                    style = spatialMetaStyle(),
                    color = palette.cautionText,
                )
            }
        }
    }
}

@Composable
private fun ChordButton(label: Int, enabled: Boolean, onClick: () -> Unit) {
    Button(
        onClick = onClick,
        enabled = enabled,
        size = ButtonDefaults.Regular,
        modifier = Modifier.spatialHitTarget(),
    ) { Text(text = stringResource(label), style = spatialMetaStyle(), maxLines = 1) }
}

private enum class ViewportGestureMode {
    Idle,
    SinglePointerWebView,
    Pan,
    Pinch,
}

private class ScreenPageHandle {
    var webView: WebView? = null
        private set
    private var control: Boolean? = null
    private var nextToken: Long = 1L
    var activeToken: Long = 0L
        private set

    fun attach(view: WebView) {
        webView = view
        control = null
        activeToken = nextToken++
    }

    fun reloaded() {
        control = null
        activeToken = if (webView != null) nextToken++ else 0L
    }

    /** Synchronously invalidates pending JS evaluations on reload request before recomposition completes. */
    fun invalidatePending() {
        control = null
        activeToken = 0L
    }

    fun detach(view: WebView) {
        if (webView === view) {
            webView = null
            control = null
            activeToken = 0L
        }
    }

    fun cancelActiveTouch() {
        val view = webView ?: return
        val now = SystemClock.uptimeMillis()
        val cancel = MotionEvent.obtain(now, now, MotionEvent.ACTION_CANCEL, 0f, 0f, 0)
        try {
            view.dispatchTouchEvent(cancel)
        } finally {
            cancel.recycle()
        }
    }

    /** Sends JS `setControl` and updates Android focus only when [on] actually changes (zero per-recomposition JS churn). */
    fun applyControl(view: WebView, on: Boolean, sendJs: Boolean = true) {
        if (control == on) return
        control = on
        if (sendJs) {
            view.evaluateJavascript(ScreenPageScripts.setControl(on), null)
        }
        if (on) {
            view.evaluateJavascript(ScreenPageScripts.focus(), null)
            view.requestFocus()
        } else {
            view.clearFocus()
        }
    }

    fun refocus() {
        val view = webView ?: return
        if (control != true) return
        view.evaluateJavascript(ScreenPageScripts.focus(), null)
        view.requestFocus()
    }

    fun isCurrentWebView(view: WebView, token: Long): Boolean =
        webView === view && token > 0L && activeToken == token

    fun evaluate(script: String, onResult: (String?) -> Unit) {
        if (activeToken == 0L) return
        webView?.evaluateJavascript(script) { result -> onResult(result) }
    }
}

private class ScreenPageBridge(private val onEvent: (ScreenPageEvent) -> Unit) {
    private val main = Handler(Looper.getMainLooper())

    @JavascriptInterface
    fun postMessage(json: String?) {
        val event = ScreenPageEvents.parse(json) ?: return
        main.post { onEvent(event) }
    }

    companion object {
        const val NAME = "personaScreenAndroid"
    }
}

@SuppressLint("SetJavaScriptEnabled", "JavascriptInterface")
@Composable
private fun HubRemoteScreenWebView(
    allowedHubUrl: String,
    bootstrap: WebViewBootstrapHandoff,
    viewOnly: Boolean,
    phaseTakesKeys: Boolean,
    hubFingerprint: String?,
    routeEpoch: Long,
    reloadNonce: Int,
    page: ScreenPageHandle,
    onHttpsPageVerified: () -> Unit,
    onMainFrameError: () -> Unit,
    onSslPinOverride: () -> Unit,
    onSslErrorRejected: () -> Unit,
    onPhase: (ScreenPhase, Int) -> Unit,
    modifier: Modifier = Modifier,
) {
    val loadKey = "${bootstrap.bootstrapUrl}::${bootstrap.targetUrl}::$routeEpoch::$reloadNonce::$allowedHubUrl::${hubFingerprint.orEmpty()}"
    val currentOnPhase by rememberUpdatedState(onPhase)
    val currentOnHttpsVerified by rememberUpdatedState(onHttpsPageVerified)
    val currentOnMainFrameError by rememberUpdatedState(onMainFrameError)
    val currentOnSslPinOverride by rememberUpdatedState(onSslPinOverride)
    val currentOnSslErrorRejected by rememberUpdatedState(onSslErrorRejected)
    val currentViewOnly by rememberUpdatedState(viewOnly)
    val currentPhaseTakesKeys by rememberUpdatedState(phaseTakesKeys)
    val currentReloadNonceArg by rememberUpdatedState(reloadNonce)
    LaunchedEffect(loadKey) { currentOnPhase(ScreenPhase.Unknown, reloadNonce) }
    Box(modifier = modifier.clip(RoundedCornerShape(SpatialTokens.CardRadius))) {
        // Key AndroidView by loadKey so reloads recreate the WebView, client, and ScreenPageBridge
        // with fresh immutable capturedToken/capturedNonce values instead of leaving a stale bridge.
        key(loadKey) {
            AndroidView(
                modifier = Modifier.fillMaxSize(),
                factory = { context ->
                    val cornerRadiusPx = SpatialTokens.CardRadius.value * context.resources.displayMetrics.density
                    SpatialVisibleWebView(context).apply {
                        setBackgroundColor(AndroidColor.parseColor("#090D16"))
                        applyRoundedOutline(cornerRadiusPx)
                        isFocusable = true
                        isFocusableInTouchMode = true
                        settings.javaScriptEnabled = true
                        settings.domStorageEnabled = true
                        settings.mediaPlaybackRequiresUserGesture = false
                        settings.setSupportZoom(false)
                        val view = this
                        page.attach(this)
                        val capturedToken = page.activeToken
                        val capturedNonce = currentReloadNonceArg
                        addJavascriptInterface(
                            ScreenPageBridge { event ->
                                when (event) {
                                    is ScreenPageEvent.Phase -> {
                                        if (page.isCurrentWebView(view, capturedToken)) {
                                            val interactive = !currentViewOnly && event.kind.takesKeys
                                            view.evaluateJavascript(ScreenPageScripts.setControl(interactive), null)
                                            if (interactive) view.evaluateJavascript(ScreenPageScripts.focus(), null)
                                            currentOnPhase(event.kind, capturedNonce)
                                        }
                                    }
                                    ScreenPageEvent.CredentialsWanted -> if (page.isCurrentWebView(view, capturedToken)) {
                                        view.evaluateJavascript(ScreenPageScripts.signInWithForm(), null)
                                    }
                                    ScreenPageEvent.Unlock, ScreenPageEvent.Forget, is ScreenPageEvent.CredentialsWorked -> Unit
                                }
                            },
                            ScreenPageBridge.NAME,
                        )
                        webViewClient = createPinnedHubWebViewClient(
                            allowedHubUrl = allowedHubUrl,
                            hubFingerprint = hubFingerprint,
                            bootstrap = bootstrap,
                            onPageFinishedCallback = { v, url ->
                                if (page.isCurrentWebView(v, capturedToken) &&
                                    url != null &&
                                    (
                                        url.startsWith("https://", ignoreCase = true) ||
                                            HubScreenPage.isSameHubOrigin(url, allowedHubUrl)
                                        ) &&
                                    !url.contains(HubScreenPage.BOOTSTRAP_PATH_PREFIX)
                                ) {
                                    currentOnHttpsVerified()
                                }
                                if (page.isCurrentWebView(v, capturedToken)) {
                                    val interactive = !currentViewOnly && currentPhaseTakesKeys
                                    v.evaluateJavascript(ScreenPageScripts.setControl(interactive), null)
                                    if (interactive) v.evaluateJavascript(ScreenPageScripts.focus(), null)
                                }
                            },
                            onMainFrameError = {
                                if (page.isCurrentWebView(view, capturedToken)) {
                                    currentOnMainFrameError()
                                }
                            },
                            onSslPinOverride = {
                                if (page.isCurrentWebView(view, capturedToken)) {
                                    currentOnSslPinOverride()
                                }
                            },
                            onSslErrorRejected = {
                                if (page.isCurrentWebView(view, capturedToken)) {
                                    currentOnSslErrorRejected()
                                }
                            },
                        )
                        tag = loadKey
                        loadUrl(bootstrap.bootstrapUrl)
                        onResume()
                        resumeTimers()
                    }
                },
                update = { webView ->
                    page.applyControl(webView, on = !viewOnly && phaseTakesKeys, sendJs = true)
                },
                onRelease = { webView ->
                    page.detach(webView)
                    webView.onPause()
                    webView.removeJavascriptInterface(ScreenPageBridge.NAME)
                    webView.stopLoading()
                    webView.loadUrl("about:blank")
                    webView.destroy()
                },
            )
        }
    }
}

@Composable
private fun DemoRemoteScreenCanvas(
    target: RemoteScreenTarget,
    display: RemoteScreenDisplayInfo? = null,
    modifier: Modifier = Modifier,
) {
    val palette = LocalSpatialPalette.current
    Column(
        modifier = modifier
            .fillMaxSize()
            .readingSurface(fill = palette.terminalSurface, radius = SpatialTokens.WindowRadius)
            .padding(SpatialTokens.CardInset),
        verticalArrangement = Arrangement.spacedBy(SpatialTokens.GapMin),
    ) {
        Column(
            modifier = Modifier
                .weight(1f)
                .fillMaxWidth()
                .readingSurface(fill = palette.canvasSurface)
                .padding(SpatialTokens.GapRelaxed),
            verticalArrangement = Arrangement.spacedBy(SpatialTokens.GapMin),
        ) {
            Text(
                text = display?.label ?: target.machineName,
                style = spatialSubtitleStyle(),
                color = palette.terminalPrompt,
            )
            val res = display?.resolutionLabel
            if (res != null) {
                Text(
                    text = stringResource(
                        if (display.isPrimary) R.string.spacepro_remote_v2_demo_display_primary
                        else R.string.spacepro_remote_v2_demo_display_secondary,
                        res,
                    ),
                    style = spatialMetaStyle(),
                    color = palette.secondaryInk,
                )
            }
            Text(
                text = stringResource(R.string.spacepro_remote_screen_demo_note),
                style = spatialBodyStyle(),
                color = palette.terminalText,
            )
            Text(
                text = stringResource(
                    if (target.viewOnly) R.string.spacepro_remote_screen_view_only
                    else R.string.spacepro_remote_screen_control,
                ),
                style = spatialMetaStyle(),
                color = palette.needsYouText,
            )
        }
    }
}
