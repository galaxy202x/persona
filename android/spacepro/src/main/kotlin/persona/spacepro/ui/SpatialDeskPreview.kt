package persona.spacepro.ui

import androidx.compose.foundation.Canvas
import androidx.compose.foundation.background
import androidx.compose.foundation.border
import androidx.compose.foundation.layout.Arrangement
import androidx.compose.foundation.layout.BoxWithConstraints
import androidx.compose.foundation.layout.Column
import androidx.compose.foundation.layout.Row
import androidx.compose.foundation.layout.aspectRatio
import androidx.compose.foundation.layout.fillMaxWidth
import androidx.compose.foundation.layout.padding
import androidx.compose.foundation.layout.width
import androidx.compose.foundation.selection.selectable
import androidx.compose.foundation.selection.selectableGroup
import androidx.compose.foundation.shape.RoundedCornerShape
import androidx.compose.runtime.Composable
import androidx.compose.runtime.remember
import androidx.compose.ui.Alignment
import androidx.compose.ui.Modifier
import androidx.compose.ui.draw.clip
import androidx.compose.ui.geometry.CornerRadius
import androidx.compose.ui.geometry.Offset
import androidx.compose.ui.geometry.Size
import androidx.compose.ui.graphics.Color
import androidx.compose.ui.graphics.drawscope.DrawScope
import androidx.compose.ui.graphics.drawscope.Stroke
import androidx.compose.ui.graphics.drawscope.rotate
import androidx.compose.ui.platform.LocalDensity
import androidx.compose.ui.res.pluralStringResource
import androidx.compose.ui.res.stringResource
import androidx.compose.ui.semantics.Role
import androidx.compose.ui.semantics.clearAndSetSemantics
import androidx.compose.ui.semantics.contentDescription
import androidx.compose.ui.text.style.TextAlign
import com.pico.spatial.ui.design.Text
import persona.spacepro.R
import persona.spacepro.state.PrimaryDestination
import persona.spacepro.state.SpatialDeskPresetKind
import persona.spacepro.state.SpatialDeskPresetPlan
import persona.spacepro.state.SpatialDeskPresetsModel
import persona.spacepro.state.SpatialUiState

/** A schematic of window roles only. Never put real chat text, screen captures or target IDs in Settings. */
internal data class DeskPreview(
    val home: PrimaryDestination,
    val sidebar: Boolean,
    val overview: Boolean,
    val agentWindows: Int,
    val screen: Boolean,
) {
    companion object {
        // The state exposes the current detached target. Other OS windows may still be open.
        fun currentFocus(state: SpatialUiState): DeskPreview {
            val active = SpatialDeskPresetsModel.captureCurrentSnapshot(
                state, attachedDetachedKeys = emptyList(),
                overviewOpen = state.overviewWindowOpen && !state.overviewExcludedByFocus,
            )
            return DeskPreview(
                state.primaryDestination, !state.sidebarCollapsed, active.overviewOpen,
                active.normalizedDetachedKeys.size, active.remoteScreenMachineId != null,
            )
        }

        fun from(plan: SpatialDeskPresetPlan) = DeskPreview(
            plan.primaryDestination, !plan.sidebarCollapsed, plan.openOverviewWindow,
            plan.detachedAgentKeys.size, plan.remoteScreenMachine?.let { it.online && !it.pending } == true,
        )
    }
}

/** These comparisons exist only inside the expanded settings section. */
@Composable
internal fun SpatialDeskChoices(state: SpatialUiState, onChoose: (SpatialDeskPresetKind) -> Unit) {
    val plans = remember(
        state.machineTelemetry.hubGeneration, state.sessions, state.machines, state.agentLifecycle.pendingRemovals,
        state.actionableCountBySession, state.activeRemoteScreenMachineId, state.activeAssistantSession?.key,
    ) {
        SpatialDeskPresetsModel.previewPlans(state).mapValues { DeskPreview.from(it.value) }
    }
    val before = remember(
        state.sessions, state.machines, state.agentLifecycle.pendingRemovals, state.primaryDestination,
        state.sidebarCollapsed, state.overviewWindowOpen, state.overviewExcludedByFocus,
        state.poppedAgentWindowKey, state.activeRemoteScreenMachineId,
    ) { DeskPreview.currentFocus(state) }

    Column(
        modifier = Modifier.selectableGroup(),
        verticalArrangement = Arrangement.spacedBy(SpatialTokens.GapMin),
    ) {
        plans.forEach { (preset, after) ->
            DeskChoice(preset, before, after, state.activeDeskPreset == preset) { onChoose(preset) }
        }
    }
}

@Composable
private fun DeskChoice(
    preset: SpatialDeskPresetKind,
    before: DeskPreview,
    after: DeskPreview,
    active: Boolean,
    onChoose: () -> Unit,
) {
    val palette = LocalSpatialPalette.current
    val shape = RoundedCornerShape(SpatialTokens.ControlRadius)
    val titleStyle = spatialSubtitleStyle()
    val titleSpace = with(LocalDensity.current) { titleStyle.fontSize.toDp() * 12 }
    val chartWidth = SpatialTokens.HitMin * 4
    BoxWithConstraints(
        modifier = Modifier
            .fillMaxWidth()
            .clip(shape)
            .background(if (active) palette.selectedSurface else palette.cardSurface)
            .border(SpatialTokens.Hairline, if (active) palette.strongAccentInk else palette.subtleBorder, shape)
            .spatialHitTarget()
            .spatialAdaptiveHover()
            .selectable(selected = active, role = Role.RadioButton, onClick = onChoose)
            .padding(SpatialTokens.CardInset),
    ) {
        val legend: @Composable () -> Unit = {
            Column(verticalArrangement = Arrangement.spacedBy(SpatialTokens.TightGap)) {
                Text(
                    text = presetLabel(preset),
                    style = titleStyle,
                    color = if (active) palette.strongAccentInk else palette.primaryInk,
                )
                Text(
                    text = if (preset == SpatialDeskPresetKind.Focus) stringResource(R.string.spacepro_desk_focus_effect)
                        else summary(after),
                    style = spatialBodyStyle(),
                    color = palette.secondaryInk,
                )
                val missing = when {
                    preset == SpatialDeskPresetKind.MultiAgentCommand && !after.screen && after.agentWindows == 0 ->
                        R.string.spacepro_desk_no_companions
                    preset == SpatialDeskPresetKind.MultiAgentCommand && !after.screen ->
                        R.string.spacepro_desk_no_screen
                    preset != SpatialDeskPresetKind.Focus && after.agentWindows == 0 ->
                        R.string.spacepro_desk_no_agent
                    else -> null
                }
                if (missing != null) {
                    Text(text = stringResource(missing), style = spatialMetaStyle(), color = palette.cautionText)
                }
                if (active) {
                    Row(
                        horizontalArrangement = Arrangement.spacedBy(SpatialTokens.CompactGap),
                        verticalAlignment = Alignment.CenterVertically,
                    ) {
                        SpatialLeadingIcon(R.drawable.ic_spacepro_check, tint = palette.strongAccentInk)
                        Text(
                            stringResource(R.string.spacepro_desk_preset_active),
                            style = spatialMetaStyle(),
                            color = palette.strongAccentInk,
                        )
                    }
                }
            }
        }
        if (maxWidth < chartWidth + SpatialTokens.GapMin + titleSpace) {
            Column(verticalArrangement = Arrangement.spacedBy(SpatialTokens.GapCozy)) {
                legend()
                Comparison(before, after, Modifier.width(chartWidth))
            }
        } else {
            Row(
                horizontalArrangement = Arrangement.spacedBy(SpatialTokens.GapMin),
                verticalAlignment = Alignment.CenterVertically,
            ) {
                Comparison(before, after, Modifier.width(chartWidth))
                legend()
            }
        }
    }
}

@Composable
private fun summary(layout: DeskPreview): String = listOfNotNull(
    stringResource(
        if (layout.home == PrimaryDestination.Assistant) R.string.spacepro_nav_assistant else R.string.spacepro_nav_agents,
    ),
    if (!layout.sidebar) stringResource(R.string.spacepro_desk_no_sidebar) else null,
    if (layout.overview) stringResource(R.string.spacepro_overview_title) else null,
    if (layout.agentWindows > 0) {
        pluralStringResource(R.plurals.spacepro_desk_agent_windows, layout.agentWindows, layout.agentWindows)
    } else null,
    if (layout.screen) stringResource(R.string.spacepro_desk_remote) else null,
).joinToString(" · ")

@Composable
private fun Comparison(before: DeskPreview, after: DeskPreview, modifier: Modifier) {
    val palette = LocalSpatialPalette.current
    val currentLabel = stringResource(R.string.spacepro_desk_current)
    val currentDescription = stringResource(R.string.spacepro_desk_current_description, summary(before))
    // The visible legend beside this diagram already describes the proposed layout.
    Row(
        modifier = modifier.clearAndSetSemantics { contentDescription = currentDescription },
        verticalAlignment = Alignment.CenterVertically,
        horizontalArrangement = Arrangement.spacedBy(SpatialTokens.TightGap),
    ) {
        Miniature(before, currentLabel, palette.secondaryInk, Modifier.weight(1f))
        SpatialLeadingIcon(R.drawable.ic_spacepro_arrow_right, tint = palette.secondaryInk)
        Miniature(after, stringResource(R.string.spacepro_desk_after), palette.strongAccentInk, Modifier.weight(1f))
    }
}

@Composable
private fun Miniature(layout: DeskPreview, label: String, ink: Color, modifier: Modifier) {
    val palette = LocalSpatialPalette.current
    Column(modifier, horizontalAlignment = Alignment.CenterHorizontally) {
        Canvas(Modifier.fillMaxWidth().aspectRatio(2f)) {
            drawDesk(layout, ink, palette)
        }
        Text(label, style = spatialMetaStyle(), color = ink, textAlign = TextAlign.Center)
    }
}

/** One shared stage in relative coordinates. The curved row is illustrative, positions belong to PICO OS. */
private fun DrawScope.drawDesk(layout: DeskPreview, ink: Color, palette: SpatialPalette) {
    val unit = size.width / 100f
    val line = SpatialTokens.Hairline.toPx()
    fun point(x: Float, y: Float) = Offset(x * unit, y * unit)
    fun panel(x: Float, y: Float, w: Float, h: Float, fill: Color, r: Float = 3f) {
        val origin = point(x, y)
        val extent = Size(w * unit, h * unit)
        val corners = CornerRadius(r * unit)
        drawRoundRect(fill, origin, extent, corners)
        drawRoundRect(ink, origin, extent, corners, style = Stroke(line))
    }
    val centerY = if (layout.screen) 31f else 24f
    if (layout.screen) {
        panel(36f, 1f, 28f, 12f, palette.terminalSurface)
        drawLine(ink, point(45f, 15f), point(55f, 15f), line)
    }
    if (layout.overview) {
        rotate(-6f, point(12f, 25f)) {
            panel(3f, 11f, 14f, 26f, palette.floatingGlass)
            drawCircle(ink, 2.5f * unit, point(10f, 18f))
            drawLine(ink, point(6f, 25f), point(14f, 25f), line)
            drawLine(ink, point(6f, 30f), point(12f, 30f), line)
        }
    }
    repeat(layout.agentWindows) { index ->
        val y = if (layout.agentWindows == 1) 16f else 4f + index * 22f
        rotate(6f, point(87f, y + 8f)) {
            panel(77f, y, 20f, 16f, palette.terminalSurface)
            drawLine(palette.terminalText, point(80f, y + 4f), point(84f, y + 8f), line)
            drawLine(palette.terminalText, point(84f, y + 8f), point(80f, y + 12f), line)
            drawLine(palette.terminalPrompt, point(86f, y + 11f), point(93f, y + 11f), line)
        }
    }
    panel(26f, centerY - 13f, 48f, 26f, palette.floatingGlass, 4f)
    if (layout.sidebar) {
        drawLine(ink, point(36f, centerY - 11f), point(36f, centerY + 11f), line)
    }
    val start = if (layout.sidebar) 40f else 31f
    if (layout.home == PrimaryDestination.Assistant) {
        drawRoundRect(ink, point(51f, centerY - 8f), Size(18f * unit, 5f * unit), CornerRadius(2f * unit))
        drawLine(ink, point(start, centerY + 2f), point(55f, centerY + 2f), line)
        drawLine(ink, point(start, centerY + 7f), point(49f, centerY + 7f), line)
    } else {
        repeat(3) { index ->
            val y = centerY - 7f + index * 7f
            drawCircle(ink, 1.5f * unit, point(start + 1f, y))
            drawLine(ink, point(start + 6f, y), point(68f, y), line)
        }
    }
    drawLine(ink, point(41f, centerY + 16f), point(59f, centerY + 16f), line)
}
