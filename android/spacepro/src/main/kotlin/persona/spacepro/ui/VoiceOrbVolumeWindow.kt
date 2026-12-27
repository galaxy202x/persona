package persona.spacepro.ui

import android.os.Build
import androidx.annotation.DrawableRes
import androidx.compose.animation.core.animateFloatAsState
import androidx.compose.foundation.Canvas
import androidx.compose.foundation.ScrollState
import androidx.compose.foundation.clickable
import androidx.compose.foundation.layout.Arrangement
import androidx.compose.foundation.layout.BoxWithConstraints
import androidx.compose.foundation.layout.Column
import androidx.compose.foundation.layout.ExperimentalLayoutApi
import androidx.compose.foundation.layout.FlowRow
import androidx.compose.foundation.layout.Row
import androidx.compose.foundation.layout.fillMaxSize
import androidx.compose.foundation.layout.fillMaxWidth
import androidx.compose.foundation.layout.height
import androidx.compose.foundation.layout.padding
import androidx.compose.foundation.layout.size
import androidx.compose.foundation.text.selection.SelectionContainer
import androidx.compose.foundation.verticalScroll
import androidx.compose.runtime.Composable
import androidx.compose.runtime.CompositionLocalProvider
import androidx.compose.runtime.DisposableEffect
import androidx.compose.runtime.LaunchedEffect
import androidx.compose.runtime.collectAsState
import androidx.compose.runtime.getValue
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.remember
import androidx.compose.runtime.setValue
import androidx.compose.ui.Alignment
import androidx.compose.ui.Modifier
import androidx.compose.ui.geometry.Offset
import androidx.compose.ui.graphics.Brush
import androidx.compose.ui.graphics.Color
import androidx.compose.ui.platform.LocalContext
import androidx.compose.ui.platform.LocalDensity
import androidx.compose.ui.res.stringResource
import androidx.compose.ui.semantics.LiveRegionMode
import androidx.compose.ui.semantics.Role
import androidx.compose.ui.semantics.clearAndSetSemantics
import androidx.compose.ui.semantics.contentDescription
import androidx.compose.ui.semantics.heading
import androidx.compose.ui.semantics.liveRegion
import androidx.compose.ui.semantics.semantics
import androidx.compose.ui.text.rememberTextMeasurer
import androidx.compose.ui.text.style.TextAlign
import androidx.compose.ui.text.style.TextOverflow
import com.pico.spatial.core.ecs.resource.ResourceLoadingException
import com.pico.spatial.ui.design.Button
import com.pico.spatial.ui.design.ButtonDefaults
import com.pico.spatial.ui.design.Text
import com.pico.spatial.ui.foundation.content.SpatialView
import com.pico.spatial.ui.foundation.effect3d.scale3D
import com.pico.spatial.ui.foundation.layout.Box3D
import com.pico.spatial.ui.foundation.layout.DepthAlignment
import com.pico.spatial.ui.foundation.layout.offset
import com.pico.spatial.ui.foundation.layout.requiredDepth
import kotlinx.coroutines.flow.StateFlow
import kotlinx.coroutines.flow.distinctUntilChanged
import kotlinx.coroutines.flow.map
import persona.spacepro.R
import persona.spacepro.i18n.SpatialLocale
import persona.spacepro.state.OrbPhase
import persona.spacepro.state.SpatialAppController
import persona.spacepro.state.SpatialOrbPanel
import persona.spacepro.state.SpatialUiState
import persona.spacepro.state.VoiceCaptureStatus
import persona.spacepro.state.VoiceEngineSource
import persona.spacepro.state.VoiceMeterFrame
import persona.spacepro.state.VoiceOrbState
import persona.spacepro.state.toSpatialOrbPanel
import persona.spacepro.voice.VoiceOrbState as RecognitionState
import persona.spacepro.voice.VoiceOrbVisuals

/**
 * Detached volumetric Spatial Voice Orb (`Form.Volumetric`):
 * suspends the 3D PBR + unlit core orb freely in open 3D space (zero 2D card slicing through the sphere),
 * paired with a Z-elevated Cloud Crystal control pill underneath.
 * High-frequency 30 Hz mic RMS/bands are collected strictly inside leaf composables so this window root
 * never recomposes on audio ticks.
 */
@OptIn(ExperimentalLayoutApi::class)
@Composable
fun VoiceOrbVolumeWindow(
    controller: SpatialAppController,
    modifier: Modifier = Modifier,
) {
    val initial = remember(controller) { controller.state.value.toSpatialOrbPanel() }
    val changes = remember(controller) {
        controller.state.map(SpatialUiState::toSpatialOrbPanel).distinctUntilChanged()
    }
    val panel by changes.collectAsState(initial = initial)
    val palette = LocalSpatialPalette.current
    val context = LocalContext.current
    val voice = panel.voice
    val phase = panel.phase
    val token = voice.captureToken
    val haptic = rememberSpatialConfirmHaptic()
    val playSound = rememberSpatialAudioFeedback()
    val access = phase == OrbPhase.Access
    val captureEnabled = access || panel.canRecord || panel.canStop
    val captureLabel = stringResource(
        when {
            access -> R.string.spacepro_voice_orb_grant_permission
            panel.canStop -> R.string.spacepro_voice_orb_stop
            else -> R.string.spacepro_voice_orb_listen
        },
    )
    val captureAction: () -> Unit = {
        when {
            panel.canStop -> {
                controller.stopOrbCapture(token)
                haptic()
                playSound(SpatialSoundCue.Off)
            }
            captureEnabled && panel == controller.state.value.toSpatialOrbPanel() -> {
                if (access) {
                    controller.requestRecordAudioPermission(context)
                } else {
                    haptic()
                    playSound(SpatialSoundCue.On)
                    controller.startVoiceListening(context)
                }
            }
            else -> Unit
        }
    }
    DisposableEffect(controller) {
        onDispose { controller.dismissVoiceOrb() }
    }

    Column(
        modifier = modifier.fillMaxSize().padding(SpatialTokens.CardInset),
        horizontalAlignment = Alignment.CenterHorizontally,
        verticalArrangement = Arrangement.spacedBy(SpatialTokens.GapMin),
    ) {
        VolumetricAudioOrb(
            voice = voice,
            recognition = panel.capture.voiceOrb,
            meterFlow = controller.voiceMeter,
            actionLabel = captureLabel,
            enabled = captureEnabled,
            onTapOrb = captureAction,
        )
        // A fixed stage and action rail leave the space between them to the words. Late recognition
        // updates must never move a gaze target or change the stop target into a send action.
        Column(
            modifier = Modifier
                .weight(1f)
                .fillMaxWidth()
                .offset(z = SpatialTokens.GapMin)
                .adaptiveGlassSurface(
                    fill = palette.floatingGlass,
                    rim = palette.rimLight,
                    radius = SpatialTokens.WindowRadius,
                    elevation = SpatialTokens.ControlElevation,
                )
                .padding(SpatialTokens.GapMin),
            horizontalAlignment = Alignment.CenterHorizontally,
            verticalArrangement = Arrangement.spacedBy(SpatialTokens.GapCozy),
        ) {
            OrbHeading(panel)
            val transcript = voice.activeTranscript
            val reading = remember(token, phase) { ScrollState(0) }
            LaunchedEffect(token, transcript, phase) {
                if (transcript.isNotBlank() && phase == OrbPhase.Listening) {
                    val _ = reading.scrollTo(Int.MAX_VALUE)
                }
            }
            Column(
                modifier = Modifier.weight(1f).fillMaxWidth()
                    .readingSurface(palette.readingInset)
                    .verticalScroll(reading)
                    .padding(SpatialTokens.GapCozy),
                verticalArrangement = Arrangement.spacedBy(SpatialTokens.GapCozy),
                horizontalAlignment = Alignment.CenterHorizontally,
            ) {
                if (panel.canStop && !LocalSpatialReduceMotion.current) {
                    LiveSpeechWaveformRibbon(controller.voiceMeter, voice.aecAttached)
                }
                Text(
                    text = orbHint(panel),
                    style = spatialMetaStyle(),
                    color = if (phase == OrbPhase.Error || panel.changedChat) palette.dangerAccent else palette.secondaryInk,
                    textAlign = TextAlign.Center,
                )
                if (transcript.isNotBlank()) {
                    val words: @Composable () -> Unit = {
                        Text(
                            text = transcript,
                            modifier = Modifier.fillMaxWidth(),
                            style = spatialBodyStyle(),
                            color = palette.primaryInk,
                        )
                    }
                    if (phase == OrbPhase.Review) SelectionContainer(content = words) else words()
                } else if (panel.canUsePrompts) {
                    val prompts = listOf(
                        R.string.spacepro_orb_ask_pending to R.string.spacepro_voice_prompt_status,
                        R.string.spacepro_orb_ask_progress to R.string.spacepro_voice_prompt_summary,
                    )
                    FlowRow(
                        horizontalArrangement = Arrangement.spacedBy(SpatialTokens.GapMin, Alignment.CenterHorizontally),
                        verticalArrangement = Arrangement.spacedBy(SpatialTokens.GapMin),
                    ) {
                        prompts.forEach { (label, prompt) ->
                            val text = stringResource(prompt)
                            Button(
                                onClick = { controller.dispatchQuickVoicePrompt(text, panel) },
                                modifier = Modifier.spatialHitTarget(),
                                size = ButtonDefaults.Regular,
                                colors = ButtonDefaults.buttonColors(
                                    containerColor = palette.controlFill, contentColor = palette.primaryInk,
                                ),
                                trailingIcon = { SpatialLeadingIcon(R.drawable.ic_spacepro_send, tint = palette.strongAccentInk) },
                            ) {
                                Text(stringResource(label), style = spatialMetaStyle(), maxLines = 1)
                            }
                        }
                    }
                }
            }

            Row(
                modifier = Modifier.fillMaxWidth(),
                horizontalArrangement = Arrangement.spacedBy(SpatialTokens.DestructiveGap),
                verticalAlignment = Alignment.CenterVertically,
            ) {
                val interrupt = panel.canInterrupt
                val canSend = panel.canSend
                val secondaryLabel = stringResource(
                    if (interrupt) R.string.spacepro_voice_orb_interrupt else R.string.spacepro_cancel,
                )
                Button(
                    onClick = {
                        if (interrupt) {
                            if (panel == controller.state.value.toSpatialOrbPanel()) {
                                panel.recipient?.let { controller.interruptSession(it, expectedHubGen = panel.hubGeneration) }
                            }
                        } else if (panel.canCancel) {
                            controller.cancelOrbCapture(token)
                        }
                        playSound(SpatialSoundCue.Close)
                    },
                    modifier = Modifier.weight(1f).height(SpatialTokens.HitMin),
                    enabled = panel.canCancel || interrupt,
                    size = ButtonDefaults.Regular,
                    colors = ButtonDefaults.buttonColors(
                        containerColor = if (interrupt) palette.dangerContainer else palette.controlFill,
                        contentColor = if (interrupt) palette.dangerAccent else palette.primaryInk,
                    ),
                ) {
                    OrbButtonLabel(
                        text = secondaryLabel,
                        icon = if (interrupt) R.drawable.ic_spacepro_stop else R.drawable.ic_spacepro_close,
                    )
                }
                Button(
                    onClick = {
                        if (panel == controller.state.value.toSpatialOrbPanel()) captureAction()
                    },
                    enabled = captureEnabled,
                    modifier = Modifier.weight(1f).height(SpatialTokens.HitMin),
                    size = ButtonDefaults.Regular,
                    colors = ButtonDefaults.buttonColors(
                        containerColor = if (panel.canStop) palette.cautionContainer else palette.accentFill,
                        contentColor = if (panel.canStop) palette.cautionText else palette.onAccent,
                    ),
                ) {
                    OrbButtonLabel(
                        text = stringResource(
                            when {
                                access -> R.string.spacepro_orb_allow
                                panel.canStop -> R.string.spacepro_orb_stop
                                else -> R.string.spacepro_orb_start
                            },
                        ),
                        icon = if (panel.canStop) R.drawable.ic_spacepro_stop else R.drawable.ic_spacepro_voice,
                        spoken = captureLabel,
                    )
                }
                Button(
                    onClick = {
                        if (canSend) {
                            controller.sendReviewedOrbTranscript(panel)
                            haptic()
                        }
                    },
                    enabled = canSend,
                    modifier = Modifier.weight(1f).height(SpatialTokens.HitMin),
                    size = ButtonDefaults.Regular,
                    colors = ButtonDefaults.buttonColors(
                        containerColor = palette.accentFill,
                        contentColor = palette.onAccent,
                    ),
                ) {
                    OrbButtonLabel(stringResource(R.string.spacepro_voice_orb_send), R.drawable.ic_spacepro_send)
                }
            }
        }
    }
}

@Composable
private fun OrbButtonLabel(text: String, @DrawableRes icon: Int, spoken: String = text) {
    val style = spatialMetaStyle()
    val measurer = rememberTextMeasurer()
    BoxWithConstraints(contentAlignment = Alignment.Center) {
        val label = measurer.measure(text = text, style = style, maxLines = 1)
        val availableWidth = constraints.maxWidth
        if (label.size.width > availableWidth || label.size.height > constraints.maxHeight) {
            SpatialLeadingIcon(icon, contentDescription = spoken)
        } else {
            Row(
                verticalAlignment = Alignment.CenterVertically,
                horizontalArrangement = Arrangement.spacedBy(SpatialTokens.ComposerInset),
                modifier = Modifier.clearAndSetSemantics { contentDescription = spoken },
            ) {
                val iconWidth = with(LocalDensity.current) {
                    (SpatialTokens.SmallIcon + SpatialTokens.ComposerInset).roundToPx()
                }
                if (label.size.width + iconWidth <= availableWidth) SpatialLeadingIcon(icon)
                Text(text, style = style, maxLines = 1)
            }
        }
    }
}

@Composable
private fun OrbHeading(panel: SpatialOrbPanel) {
    val palette = LocalSpatialPalette.current
    val phase = panel.phase
    val title = stringResource(
        when (phase) {
            OrbPhase.InUse -> R.string.spacepro_orb_in_use
            OrbPhase.Ready -> R.string.spacepro_voice_orb_ready_title
            OrbPhase.Access -> R.string.spacepro_voice_orb_permission_title
            OrbPhase.Listening -> R.string.spacepro_voice_orb_listening_title
            OrbPhase.Transcribing -> R.string.spacepro_voice_orb_processing_title
            OrbPhase.Review -> R.string.spacepro_orb_ready
            OrbPhase.Error -> R.string.spacepro_orb_unavailable
        },
    )
    val color = when (phase) {
        OrbPhase.Listening -> palette.strongAccentInk
        OrbPhase.Transcribing -> palette.workingText
        OrbPhase.Error -> palette.dangerAccent
        else -> palette.primaryInk
    }
    Column(
        modifier = Modifier.fillMaxWidth(),
        horizontalAlignment = Alignment.CenterHorizontally,
        verticalArrangement = Arrangement.spacedBy(SpatialTokens.TightGap),
    ) {
        Text(
            text = title,
            color = color,
            style = spatialTitleStyle(),
            modifier = Modifier.semantics {
                heading()
                liveRegion = LiveRegionMode.Polite
            },
            textAlign = TextAlign.Center,
            maxLines = 2,
            overflow = TextOverflow.Ellipsis,
        )
        if (panel.recipient != null && !panel.changedChat) {
            val recipient = when {
                panel.mainChat -> stringResource(R.string.spacepro_main_chat)
                !panel.title.isNullOrBlank() -> panel.title
                else -> stringResource(R.string.spacepro_nav_assistant)
            }
            Text(
                text = stringResource(R.string.spacepro_orb_to, recipient),
                style = spatialMetaStyle(),
                color = palette.secondaryInk,
                maxLines = 1,
                overflow = TextOverflow.Ellipsis,
            )
        }
    }
}

@Composable
private fun orbHint(panel: SpatialOrbPanel): String {
    val voice = panel.voice
    return when {
        panel.phase == OrbPhase.InUse -> stringResource(R.string.spacepro_orb_in_use_hint)
        panel.phase == OrbPhase.Access -> stringResource(R.string.spacepro_orb_access)
        panel.phase == OrbPhase.Transcribing -> stringResource(R.string.spacepro_orb_waiting)
        panel.changedChat -> stringResource(R.string.spacepro_orb_change_back)
        voice.isListening -> stringResource(
            when (voice.engineSource) {
                VoiceEngineSource.HubDictation -> R.string.spacepro_voice_engine_hub
                VoiceEngineSource.DeviceRecognizer -> R.string.spacepro_voice_engine_device
                VoiceEngineSource.MicOnly -> R.string.spacepro_orb_mic_only
                VoiceEngineSource.None -> R.string.spacepro_voice_engine_mic_only
            },
        )
        panel.phase == OrbPhase.Error -> localizedVoiceError(voice.errorMessage)
        !panel.connected -> stringResource(R.string.spacepro_voice_orb_not_connected)
        !panel.writable -> stringResource(R.string.spacepro_orb_no_chat)
        panel.phase == OrbPhase.Review -> stringResource(
            if (voice.status == VoiceCaptureStatus.Error || !panel.canSend) R.string.spacepro_orb_incomplete
            else R.string.spacepro_orb_stopped,
        )
        panel.capture.voiceOrb is RecognitionState.Unavailable -> stringResource(R.string.spacepro_voice_orb_unavailable)
        else -> stringResource(R.string.spacepro_orb_welcome)
    }
}

@Composable
private fun VolumetricAudioOrb(
    voice: VoiceOrbState,
    recognition: RecognitionState,
    meterFlow: StateFlow<VoiceMeterFrame>,
    actionLabel: String,
    enabled: Boolean,
    onTapOrb: () -> Unit,
) {
    val palette = LocalSpatialPalette.current
    val reduceMotion = LocalSpatialReduceMotion.current
    val meter = if (voice.isListening && !reduceMotion) meterFlow.collectAsState().value else VoiceMeterFrame.Silent
    val targetRms = meter.rms.takeIf { it.isFinite() }?.coerceIn(0f, 1f) ?: 0f
    val smoothRms by animateFloatAsState(
        targetValue = targetRms,
        animationSpec = SpatialMotion.floatSpec(reduceMotion),
        label = "voice_rms_spring",
    )
    val tint = when {
        voice.status == VoiceCaptureStatus.Error -> palette.dangerAccent
        voice.status == VoiceCaptureStatus.Processing -> palette.workingDot
        voice.isListening && meter.speechDetected -> palette.accent
        voice.isListening -> palette.unreadDot
        else -> palette.accent
    }
    val orbScale = 1f + if (voice.isListening && !reduceMotion) smoothRms * 0.16f else 0f

    val isPicoDevice = remember {
        Build.MANUFACTURER.contains("pico", ignoreCase = true) ||
            Build.BRAND.contains("pico", ignoreCase = true)
    }

    Box3D(
        modifier = Modifier
            .size(SpatialTokens.OrbSlot)
            .spatialAdaptiveHover(SpatialTokens.PillRadius)
            .semantics { contentDescription = actionLabel }
            .clickable(enabled = enabled, role = Role.Button, onClick = onTapOrb),
        depthAlignment = DepthAlignment.DepthCenter,
    ) {
        var sceneFailed by remember { mutableStateOf(false) }
        if (isPicoDevice && !sceneFailed) {
            VoiceOrb3D(
                orb = recognition,
                liveRms = if (voice.isListening && !reduceMotion) smoothRms else 0f,
                resting = !enabled && voice.status != VoiceCaptureStatus.Processing,
                onSceneFailed = { sceneFailed = true },
                modifier = Modifier.size(SpatialTokens.OrbStage).scale3D(orbScale),
            )
        } else {
            Canvas(
                modifier = Modifier.size(SpatialTokens.OrbStage).scale3D(orbScale),
            ) {
                val radius = size.minDimension * 0.44f
                val haloRadius = radius * (1.08f + smoothRms * 0.14f)
                drawCircle(
                    brush = Brush.radialGradient(
                        colors = listOf(tint.copy(alpha = 0.28f), Color.Transparent),
                        center = center,
                        radius = haloRadius,
                    ),
                    center = center,
                    radius = haloRadius,
                )
                val highlight = center - Offset(radius * 0.32f, radius * 0.44f)
                drawCircle(
                    brush = Brush.radialGradient(
                        colors = listOf(Color.White.copy(alpha = 0.94f), tint.copy(alpha = 0.58f), tint.copy(alpha = 0.90f)),
                        center = highlight,
                        radius = radius * 1.65f,
                    ),
                    center = center,
                    radius = radius,
                )
            }
        }
    }
}

/**
 * The 3D orb: built once in `initial`, restyled in `update` when the recognition visual or live RMS changes.
 * Explicitly binds the unwrapped Activity context around `SpatialView` so `ContextExtKt.findActivity`
 * always succeeds on PICO OS 6 regardless of upstream `LocalContext` wrappers.
 */
@Composable
private fun VoiceOrb3D(
    orb: RecognitionState,
    liveRms: Float,
    resting: Boolean,
    onSceneFailed: () -> Unit,
    modifier: Modifier = Modifier,
) {
    val currentContext = LocalContext.current
    val reduceMotion = LocalSpatialReduceMotion.current
    val activityContext = remember(currentContext) {
        SpatialLocale.findActivity(currentContext) ?: currentContext
    }
    val visual = remember(orb, reduceMotion, resting) {
        VoiceOrbVisuals.of(orb).let { if (reduceMotion || resting) VoiceOrbVisuals.withoutMotion(it) else it }
    }
    val scene = remember { VoiceOrbScene() }
    var failed by remember { mutableStateOf(false) }
    DisposableEffect(scene) {
        onDispose { scene.close() }
    }
    CompositionLocalProvider(LocalContext provides activityContext) {
        SpatialView(
            modifier = modifier.requiredDepth(SpatialTokens.OrbStage),
            update = { _, _ ->
                if (!failed) {
                    scene.apply(visual)
                    scene.updateAudioLevel(liveRms)
                }
            },
            initial = { content, _ ->
                try {
                    content.addEntity(scene.create(visual))
                } catch (e: ResourceLoadingException) {
                    failed = true
                    onSceneFailed()
                }
            },
        )
    }
}

@Composable
private fun LiveSpeechWaveformRibbon(
    meterFlow: StateFlow<VoiceMeterFrame>,
    echoCancellation: Boolean,
) {
    // Collect levels here, never in the window or its controls. Keep the text out of the live region.
    val level = meterFlow.collectAsState().value.rms.takeIf { it.isFinite() }?.coerceIn(0f, 1f) ?: 0f
    Row(
        modifier = Modifier.fillMaxWidth(),
        horizontalArrangement = Arrangement.spacedBy(SpatialTokens.GapCozy),
        verticalAlignment = Alignment.CenterVertically,
    ) {
        SpatialWaveformCanvas(
            meterFlow = meterFlow,
            active = true,
            modifier = Modifier.weight(1f).height(SpatialTokens.MarkSize),
        )
        Text(
            text = stringResource(R.string.spacepro_voice_orb_mic_live, (level * 100).toInt()),
            style = spatialMetaStyle(),
            color = LocalSpatialPalette.current.secondaryInk,
        )
    }
    if (echoCancellation) {
        Text(
            text = stringResource(R.string.spacepro_voice_orb_aec_active),
            style = spatialMetaStyle(),
            color = LocalSpatialPalette.current.secondaryInk,
        )
    }
}
