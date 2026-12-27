package persona.spacepro.ui

import androidx.compose.foundation.background
import androidx.compose.foundation.layout.Arrangement
import androidx.compose.foundation.layout.Column
import androidx.compose.foundation.layout.Row
import androidx.compose.foundation.layout.fillMaxSize
import androidx.compose.foundation.layout.fillMaxWidth
import androidx.compose.foundation.layout.padding
import androidx.compose.foundation.layout.size
import androidx.compose.foundation.rememberScrollState
import androidx.compose.foundation.shape.RoundedCornerShape
import androidx.compose.foundation.verticalScroll
import androidx.compose.runtime.Composable
import androidx.compose.runtime.DisposableEffect
import androidx.compose.runtime.LaunchedEffect
import androidx.compose.runtime.collectAsState
import androidx.compose.runtime.getValue
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.remember
import androidx.compose.runtime.setValue
import androidx.compose.ui.Alignment
import androidx.compose.ui.Modifier
import androidx.compose.ui.draw.clip
import androidx.compose.ui.platform.LocalConfiguration
import androidx.compose.ui.platform.LocalContext
import androidx.compose.ui.res.painterResource
import androidx.compose.ui.res.stringResource
import androidx.compose.ui.semantics.LiveRegionMode
import androidx.compose.ui.semantics.heading
import androidx.compose.ui.semantics.liveRegion
import androidx.compose.ui.semantics.semantics
import androidx.compose.ui.text.style.TextOverflow
import androidx.compose.ui.unit.dp
import com.pico.spatial.ui.design.Button
import com.pico.spatial.ui.design.ButtonDefaults
import com.pico.spatial.ui.design.Icon
import com.pico.spatial.ui.design.PicoTheme
import com.pico.spatial.ui.design.Text
import kotlinx.coroutines.delay
import kotlinx.coroutines.flow.distinctUntilChanged
import kotlinx.coroutines.flow.map
import persona.core.contracts.api.ConnectionState
import persona.spacepro.R
import persona.spacepro.state.GlanceDue
import persona.spacepro.state.GlanceFollow
import persona.spacepro.state.GlanceReview
import persona.spacepro.state.OverviewGlance
import persona.spacepro.state.SpatialAppController
import persona.spacepro.state.toOverviewWindowSlice
import java.time.Instant
import java.time.ZoneId
import java.time.format.DateTimeFormatter
import java.time.format.FormatStyle

/** How often an open Overview window reads the hub again (the web Overview reads metrics every 5 minutes). */
private const val OVERVIEW_REFRESH_MS = 60_000L

/**
 * The Overview glance window (`persona_overview_window`, #21529): compact Cloud Crystal morning glance.
 */
@Composable
fun OverviewGlanceWindow(
    controller: SpatialAppController,
    modifier: Modifier = Modifier,
    bundleFocusEpoch: Long? = null,
) {
    val initialSlice = remember(controller, bundleFocusEpoch) {
        controller.state.value.toOverviewWindowSlice(bundleFocusEpoch)
    }
    val sliceFlow = remember(controller, bundleFocusEpoch) {
        controller.state.map { it.toOverviewWindowSlice(bundleFocusEpoch) }.distinctUntilChanged()
    }
    val slice by sliceFlow.collectAsState(initial = initialSlice)
    val palette = LocalSpatialPalette.current
    val hostContext = LocalContext.current
    var now by remember { mutableStateOf(Instant.now()) }
    val boundFocusEpoch = remember(controller, bundleFocusEpoch) {
        bundleFocusEpoch ?: if (!initialSlice.focusExcluded) initialSlice.overviewFocusEpoch else null
    }
    val focusExcluded = slice.focusExcluded ||
        (boundFocusEpoch != null && boundFocusEpoch < slice.overviewFocusEpoch)

    DisposableEffect(controller, focusExcluded, boundFocusEpoch) {
        val attachmentId = if (!focusExcluded) {
            controller.attachOverviewWindow(
                launchFocusEpoch = boundFocusEpoch,
                context = hostContext,
            )
        } else {
            null
        }
        onDispose {
            if (attachmentId != null) {
                controller.detachOverviewWindow(attachmentId)
            }
        }
    }
    val available = slice.connected && !focusExcluded &&
        (slice.connectionState == null || slice.connectionState == ConnectionState.Online)
    LaunchedEffect(controller, focusExcluded, available, slice.hubGeneration) {
        if (focusExcluded) {
            controller.closeExcludedOverviewWindowIfStale(hostContext)
            return@LaunchedEffect
        }
        while (true) {
            now = Instant.now()
            if (available) controller.refreshHubParity(automatic = true, expectedHubGen = slice.hubGeneration)
            delay(OVERVIEW_REFRESH_MS)
        }
    }

    val effectiveSlice = remember(slice, focusExcluded) {
        if (focusExcluded) slice.copy(connected = false, focusExcluded = true) else slice
    }
    val glance = remember(effectiveSlice, now) { OverviewGlance.from(effectiveSlice, now) }

    Column(
        modifier = modifier.fillMaxSize()
            .adaptiveGlassSurface(fill = palette.windowGlass, rim = palette.rimLight, radius = SpatialTokens.WindowRadius)
            .padding(SpatialTokens.CardInset),
        verticalArrangement = Arrangement.spacedBy(SpatialTokens.GapCozy),
    ) {
        val connection = effectiveSlice.connectionState?.spatialPresentation()
        OverviewHeader(
            now = now,
            glance = glance,
            connection = connection,
            loading = available && effectiveSlice.loading,
            refreshEnabled = available,
            onRefresh = { controller.refreshHubParity(expectedHubGen = effectiveSlice.hubGeneration) },
        )
        if (!glance.connected) {
            Text(
                text = stringResource(R.string.spacepro_overview_unpaired),
                style = spatialBodyStyle(),
                color = PicoTheme.colorScheme.labelSecondary,
                modifier = Modifier.fillMaxWidth().readingSurface(fill = palette.cardSurface).padding(SpatialTokens.GapMin),
            )
            return
        }
        if (connection?.recoveryAction == SpatialConnectionRecoveryAction.RepairConnection) {
            SpatialConnectionWarningBanner(connection)
            return
        }
        NeedsYouCard(count = glance.needsYouCount, review = glance.review, onReview = controller::reviewFromOverview)
        Column(
            modifier = Modifier.weight(1f).fillMaxWidth().verticalScroll(rememberScrollState()),
            verticalArrangement = Arrangement.spacedBy(SpatialTokens.GapCozy),
        ) {
            FollowUpCard(glance)
            DoneYesterdayCard(glance)
            ComputersCard(glance)
            TokensCard(glance)
        }
    }
}

@Composable
private fun OverviewHeader(
    now: Instant,
    glance: OverviewGlance,
    connection: SpatialConnectionPresentation?,
    loading: Boolean,
    refreshEnabled: Boolean,
    onRefresh: () -> Unit,
) {
    val palette = LocalSpatialPalette.current
    val locale = LocalConfiguration.current.locales[0]
    val date = remember(now, locale) {
        DateTimeFormatter.ofLocalizedDate(FormatStyle.MEDIUM).withLocale(locale)
            .format(now.atZone(ZoneId.systemDefault()))
    }
    Row(
        modifier = Modifier.fillMaxWidth().padding(start = SpatialTokens.ComposerInset),
        verticalAlignment = Alignment.CenterVertically,
        horizontalArrangement = Arrangement.spacedBy(SpatialTokens.GapMin),
    ) {
        Column(modifier = Modifier.weight(1f), verticalArrangement = Arrangement.spacedBy(SpatialTokens.TightGap)) {
            Text(
                text = stringResource(R.string.spacepro_overview_title),
                style = spatialTitleStyle(),
                color = palette.primaryInk,
                maxLines = 1,
                modifier = Modifier.semantics { heading() },
            )
            if (glance.connected) {
                val status = when {
                    loading -> R.string.spacepro_overview_refreshing
                    connection != null -> connection.badgeRes
                    else -> R.string.spacepro_demo_badge
                }
                Row(
                    verticalAlignment = Alignment.CenterVertically,
                    horizontalArrangement = Arrangement.spacedBy(SpatialTokens.CompactGap),
                ) {
                    StatusDot(if (loading) palette.accent else connection?.tone?.dotColor(palette) ?: palette.accent)
                    Text(
                        text = stringResource(status),
                        style = spatialMetaStyle(),
                        color = palette.secondaryInk,
                        maxLines = 1,
                        overflow = TextOverflow.Ellipsis,
                    )
                    Text(
                        text = date,
                        style = spatialMetaStyle(),
                        color = palette.secondaryInk,
                        maxLines = 1,
                        overflow = TextOverflow.Ellipsis,
                    )
                }
            }
        }
        if (glance.connected) {
            SpatialSecondaryIconButton(
                onClick = onRefresh,
                enabled = refreshEnabled && !loading,
                modifier = Modifier.spatialIconTarget(),
            ) {
                Icon(
                    painter = painterResource(R.drawable.ic_spacepro_refresh),
                    contentDescription = stringResource(R.string.spacepro_overview_refresh),
                    modifier = Modifier.size(SpatialTokens.GapRelaxed),
                )
            }
        }
    }
}

@Composable
private fun GlanceCard(title: String, count: String? = null, content: @Composable () -> Unit) {
    val palette = LocalSpatialPalette.current
    Column(
        modifier = Modifier.fillMaxWidth().readingSurface(fill = palette.cardSurface)
            .padding(horizontal = SpatialTokens.GapMin, vertical = SpatialTokens.CardInset),
        verticalArrangement = Arrangement.spacedBy(SpatialTokens.CompactGap),
    ) {
        Row(verticalAlignment = Alignment.CenterVertically) {
            Text(
                text = title,
                style = spatialSubtitleStyle(),
                color = PicoTheme.colorScheme.labelPrimary,
                maxLines = 1,
                modifier = Modifier.weight(1f).semantics { heading() },
            )
            if (count != null) Text(text = count, style = spatialMetaStyle(), color = palette.secondaryInk, maxLines = 1)
        }
        content()
    }
}

@Composable
private fun QuietLine(text: String) {
    Text(text = text, style = spatialMetaStyle(), color = LocalSpatialPalette.current.secondaryInk, maxLines = 2)
}

@Composable
private fun NeedsYouCard(count: Int, review: GlanceReview?, onReview: (GlanceReview) -> Unit) {
    val palette = LocalSpatialPalette.current
    Row(
        modifier = Modifier.fillMaxWidth()
            .readingSurface(fill = palette.floatingGlass)
            .padding(horizontal = SpatialTokens.GapMin, vertical = SpatialTokens.CardInset),
        verticalAlignment = Alignment.CenterVertically,
        horizontalArrangement = Arrangement.spacedBy(SpatialTokens.GapMin),
    ) {
        Column(
            modifier = Modifier.weight(1f).semantics(mergeDescendants = true) { liveRegion = LiveRegionMode.Polite },
            verticalArrangement = Arrangement.spacedBy(SpatialTokens.TightGap),
        ) {
            Row(
                verticalAlignment = Alignment.CenterVertically,
                horizontalArrangement = Arrangement.spacedBy(SpatialTokens.ComposerInset),
            ) {
                SpatialLeadingIcon(
                    if (count > 0) R.drawable.ic_spacepro_bell else R.drawable.ic_spacepro_check,
                    tint = if (count > 0) palette.needsYouText else palette.positiveText,
                )
                Text(
                    text = stringResource(if (count > 0) R.string.spacepro_overview_needs_you else R.string.spacepro_overview_needs_you_none),
                    style = spatialSubtitleStyle(),
                    color = palette.primaryInk,
                    maxLines = 2,
                    overflow = TextOverflow.Ellipsis,
                    modifier = Modifier.weight(1f, fill = false),
                )
                if (count > 0) CountPill(count = count, accent = palette.strongAccentInk)
            }
            if (review != null) {
                review.title?.let {
                    Text(
                        text = it,
                        style = spatialBodyStyle(),
                        color = palette.primaryInk,
                        maxLines = 1,
                        overflow = TextOverflow.Ellipsis,
                    )
                }
                val kind = interactionKindLabel(review.kind)
                Text(
                    text = review.computerName?.let { stringResource(R.string.spacepro_overview_review_source, kind, it) } ?: kind,
                    style = spatialMetaStyle(),
                    color = palette.secondaryInk,
                    maxLines = 1,
                    overflow = TextOverflow.Ellipsis,
                )
            }
        }
        if (review != null) {
            Button(
                onClick = { onReview(review) },
                size = ButtonDefaults.Regular,
                modifier = Modifier.spatialHitTarget().spatialControlFocus(SpatialTokens.PillRadius),
                colors = ButtonDefaults.buttonColors(
                    containerColor = palette.accentFill,
                    contentColor = palette.onAccent,
                ),
            ) {
                Text(
                    text = stringResource(if (review.advances) R.string.spacepro_overview_review_next else R.string.spacepro_overview_review),
                    style = spatialBodyStyle(),
                    maxLines = 1,
                )
            }
        }
    }
}

@Composable
private fun FollowUpCard(glance: OverviewGlance) {
    val palette = LocalSpatialPalette.current
    GlanceCard(title = stringResource(R.string.spacepro_overview_follow_up)) {
        if (glance.followUps.isEmpty() && glance.moreOverdueCount == 0) {
            QuietLine(stringResource(R.string.spacepro_overview_follow_none))
        }
        glance.followUps.forEach { FollowLine(it) }
        if (glance.moreOverdueCount > 0) {
            Text(
                text = stringResource(R.string.spacepro_overview_more_overdue, glance.moreOverdueCount),
                style = spatialMetaStyle(),
                color = palette.dangerAccent,
                maxLines = 1,
            )
        }
    }
}

@Composable
private fun FollowLine(row: GlanceFollow) {
    val palette = LocalSpatialPalette.current
    val locale = LocalConfiguration.current.locales[0]
    val dueText = when (row.due) {
        GlanceDue.Overdue -> stringResource(R.string.spacepro_overview_overdue)
        GlanceDue.Today -> stringResource(R.string.spacepro_overview_due_today)
        GlanceDue.Soon, GlanceDue.Later -> row.dueDay?.let { day ->
            stringResource(R.string.spacepro_overview_due_soon, day.format(DateTimeFormatter.ofLocalizedDate(FormatStyle.SHORT).withLocale(locale)))
        }
        null -> if (row.waiting) stringResource(R.string.spacepro_overview_waiting) else null
    }
    val tone = when (row.due) {
        GlanceDue.Overdue -> palette.dangerAccent
        GlanceDue.Today -> palette.cautionText
        else -> PicoTheme.colorScheme.labelTertiary
    }
    Row(verticalAlignment = Alignment.CenterVertically, horizontalArrangement = Arrangement.spacedBy(10.dp)) {
        StatusDot(color = tone, size = 8.dp)
        Text(
            text = row.title,
            style = spatialBodyStyle(),
            color = PicoTheme.colorScheme.labelPrimary,
            maxLines = 1,
            overflow = TextOverflow.Ellipsis,
            modifier = Modifier.weight(1f),
        )
        if (dueText != null) {
            Text(
                text = dueText,
                style = spatialMetaStyle(),
                color = tone,
                maxLines = 1,
                modifier = if (row.due == GlanceDue.Overdue) {
                    Modifier.clip(RoundedCornerShape(SpatialTokens.PillRadius))
                        .background(palette.dangerContainer)
                        .padding(horizontal = 8.dp, vertical = 2.dp)
                } else Modifier,
            )
        }
    }
}

@Composable
private fun DoneYesterdayCard(glance: OverviewGlance) {
    val palette = LocalSpatialPalette.current
    GlanceCard(
        title = stringResource(R.string.spacepro_overview_done_yesterday),
        count = glance.doneYesterdayCount.takeIf { it > 0 }?.toString(),
    ) {
        if (glance.doneYesterday.isEmpty()) QuietLine(stringResource(R.string.spacepro_overview_done_none))
        glance.doneYesterday.forEach { done ->
            Row(verticalAlignment = Alignment.CenterVertically, horizontalArrangement = Arrangement.spacedBy(10.dp)) {
                Icon(
                    painter = painterResource(R.drawable.ic_spacepro_check),
                    contentDescription = null,
                    modifier = Modifier.size(16.dp),
                    tint = palette.unreadDot,
                )
                Text(
                    text = done.title,
                    style = spatialBodyStyle(),
                    color = PicoTheme.colorScheme.labelSecondary,
                    maxLines = 1,
                    overflow = TextOverflow.Ellipsis,
                )
            }
        }
        val more = glance.doneYesterdayCount - glance.doneYesterday.size
        if (more > 0) QuietLine(stringResource(R.string.spacepro_overview_done_more, more))
    }
}

@Composable
private fun ComputersCard(glance: OverviewGlance) {
    GlanceCard(
        title = stringResource(R.string.spacepro_overview_computers),
        count = glance.computers.takeIf { it.isNotEmpty() }?.let {
            stringResource(R.string.spacepro_overview_computers_count, glance.onlineCount, it.size)
        },
    ) {
        if (glance.computers.isEmpty()) QuietLine(stringResource(R.string.spacepro_overview_computers_none))
        glance.computers.take(OverviewGlance.MAX_COMPUTER_ROWS).forEach { OverviewComputerTelemetryRow(it) }
    }
}

@Composable
private fun TokensCard(glance: OverviewGlance) {
    GlanceCard(title = stringResource(R.string.spacepro_overview_tokens)) {
        Row(horizontalArrangement = Arrangement.spacedBy(SpatialTokens.GapMin)) {
            TokenFigure(stringResource(R.string.spacepro_overview_tokens_today), glance.tokensToday, Modifier.weight(1f))
            TokenFigure(stringResource(R.string.spacepro_overview_tokens_yesterday), glance.tokensYesterday, Modifier.weight(1f))
        }
    }
}

@Composable
private fun TokenFigure(label: String, tokens: Long?, modifier: Modifier) {
    Column(modifier = modifier) {
        Text(text = label, style = spatialMetaStyle(), color = PicoTheme.colorScheme.labelTertiary, maxLines = 1)
        Text(
            text = tokens?.let(::formatCompactTokens) ?: stringResource(R.string.spacepro_overview_no_data),
            style = if (tokens == null) spatialMetaStyle() else spatialTitleStyle(),
            color = PicoTheme.colorScheme.labelPrimary, maxLines = 2,
        )
    }
}
