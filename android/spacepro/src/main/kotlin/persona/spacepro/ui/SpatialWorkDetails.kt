package persona.spacepro.ui

import androidx.compose.animation.AnimatedVisibility
import androidx.compose.animation.ExitTransition
import androidx.compose.foundation.background
import androidx.compose.foundation.clickable
import androidx.compose.foundation.layout.Arrangement
import androidx.compose.foundation.layout.Box
import androidx.compose.foundation.layout.Column
import androidx.compose.foundation.layout.PaddingValues
import androidx.compose.foundation.layout.Row
import androidx.compose.foundation.layout.fillMaxWidth
import androidx.compose.foundation.layout.heightIn
import androidx.compose.foundation.layout.padding
import androidx.compose.foundation.layout.widthIn
import androidx.compose.foundation.lazy.LazyColumn
import androidx.compose.foundation.lazy.LazyListScope
import androidx.compose.foundation.shape.RoundedCornerShape
import androidx.compose.runtime.Composable
import androidx.compose.runtime.LaunchedEffect
import androidx.compose.runtime.getValue
import androidx.compose.runtime.mutableStateMapOf
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.remember
import androidx.compose.runtime.setValue
import androidx.compose.ui.Alignment
import androidx.compose.ui.Modifier
import androidx.compose.ui.draw.clip
import androidx.compose.ui.graphics.graphicsLayer
import androidx.compose.ui.res.pluralStringResource
import androidx.compose.ui.res.stringResource
import androidx.compose.ui.semantics.Role
import androidx.compose.ui.semantics.semantics
import androidx.compose.ui.semantics.stateDescription
import androidx.compose.ui.text.font.FontWeight
import androidx.compose.ui.text.style.TextOverflow
import androidx.compose.ui.unit.Dp
import com.pico.spatial.ui.design.Text
import persona.core.contracts.Item
import persona.spacepro.R
import persona.spacepro.state.SpatialWorkPage
import persona.spacepro.state.SpatialWorkRead
import persona.spacepro.state.ToolStepSummary
import persona.spacepro.state.TranscriptRow

/**
 * The last public update occupies the reply slot until an answer replaces it. A system notice
 * (including an interruption) or a late tool result must not erase it from a previous exchange.
 * Only projected, visible records participate. A history placeholder never exposes its contents.
 */
internal fun workReplyPreviews(rows: List<TranscriptRow>): Map<String, String> = buildMap {
    var needsReply = true
    for (row in rows.asReversed()) {
        when (row) {
            is TranscriptRow.SupervisionRow -> needsReply = true
            is TranscriptRow.MessageRow -> when {
                row.isUser -> needsReply = true
                row.itemRole == "assistant" && row.text.isNotBlank() -> needsReply = false
            }
            is TranscriptRow.ToolGroupRow -> {
                if (!needsReply) continue
                val update = row.steps.lastOrNull {
                    it.record?.narration == true && it.record.codexHeartbeatQuiet != true && it.detail.isNotBlank()
                } ?: continue
                this[row.stableId] = update.detail
                needsReply = false
            }
        }
    }
}

/** One quiet disclosure for Assistant, the inspector and detached conversations. Only the header toggles it. */
@Composable
internal fun SpatialWorkDetails(
    row: TranscriptRow.ToolGroupRow,
    expanded: Boolean,
    running: Boolean,
    maxHeight: Dp,
    history: String?,
    onToggle: () -> Unit,
    read: suspend (SpatialWorkRead) -> SpatialWorkPage?,
    image: @Composable (Item) -> Unit,
    replyPreview: String? = null,
) {
    val palette = LocalSpatialPalette.current
    val count = pluralStringResource(R.plurals.spacepro_work_steps, row.stepCount, row.stepCount)
    val label = if (running) stringResource(R.string.spacepro_work_running, count) else count
    val disclosure = stringResource(if (expanded) R.string.spacepro_state_expanded else R.string.spacepro_state_collapsed)
    val shape = RoundedCornerShape(SpatialTokens.ControlRadius)
    val confirm = rememberSpatialConfirmHaptic()
    Column(
        modifier = Modifier.widthIn(max = SpatialTokens.ReadingWidth).fillMaxWidth()
            .clip(shape).background(palette.readingInset),
    ) {
        Row(
            modifier = Modifier.fillMaxWidth().spatialCompactHitTarget().clip(shape)
                .spatialAdaptiveHover().clickable(role = Role.Button) {
                    confirm()
                    onToggle()
                }
                .semantics { stateDescription = disclosure }
                .padding(horizontal = SpatialTokens.GapMin, vertical = SpatialTokens.ComposerInset),
            horizontalArrangement = Arrangement.spacedBy(SpatialTokens.GapCozy),
            verticalAlignment = Alignment.CenterVertically,
        ) {
            StatusDot(if (running) palette.workingDot else palette.secondaryInk, SpatialTokens.StatusDotSize)
            Text(
                text = label,
                style = spatialBodyStyle(),
                color = if (running) palette.workingText else palette.secondaryInk,
                maxLines = 1,
                overflow = TextOverflow.Ellipsis,
                modifier = Modifier.weight(1f),
            )
            Box(Modifier.graphicsLayer { rotationZ = if (expanded) 90f else 0f }) {
                SpatialLeadingIcon(R.drawable.ic_spacepro_arrow_right, tint = palette.secondaryInk)
            }
        }
        if (!expanded && replyPreview != null) {
            SpatialMarkdownText(
                markdown = replyPreview,
                textColor = palette.primaryInk,
                streaming = running,
                modifier = Modifier.padding(
                    start = SpatialTokens.GapMin, end = SpatialTokens.GapMin, bottom = SpatialTokens.GapCozy,
                ),
            )
        }
        AnimatedVisibility(
            visible = expanded,
            enter = SpatialMotion.fadeEnter(LocalSpatialReduceMotion.current),
            exit = ExitTransition.None,
        ) {
            // Keep the header reachable while paging long runs. Closing this disclosure cancels its reads.
            val pages = remember { mutableStateMapOf<SpatialWorkRead, SpatialWorkPage>() }
            LazyColumn(
                modifier = Modifier.fillMaxWidth().heightIn(max = maxHeight),
                contentPadding = PaddingValues(horizontal = SpatialTokens.GapMin, vertical = SpatialTokens.ComposerInset),
            ) {
                for (step in row.steps) {
                    val anchor = step.record ?: continue
                    if (anchor.kind != "fold") {
                        workRecord(anchor, step, history, pages, read, image)
                        continue
                    }
                    var cursor: SpatialWorkRead.Range? = SpatialWorkRead.Range(anchor, history)
                    while (cursor != null) {
                        val request = cursor
                        val page = pages[request]
                        if (page == null) {
                            item(key = "page/${request.fromSeq}/${anchor.id}") {
                                WorkReadAction(request, read) { pages[request] = it }
                            }
                            break
                        }
                        for (entry in page.steps) workRecord(anchor, entry, history, pages, read, image)
                        cursor = page.next
                    }
                }
            }
        }
    }
}

private fun LazyListScope.workRecord(
    anchor: Item,
    preview: ToolStepSummary,
    history: String?,
    pages: MutableMap<SpatialWorkRead, SpatialWorkPage>,
    read: suspend (SpatialWorkRead) -> SpatialWorkPage?,
    image: @Composable (Item) -> Unit,
) {
    val request = preview.record?.takeIf { it.fullSize != null }?.let { SpatialWorkRead.Full(anchor, history, it) }
    val step = request?.let { pages[it]?.steps?.singleOrNull() } ?: preview
    val record = step.record ?: return
    val id = "${anchor.id.length}/${anchor.id}/${step.id}"
    item(key = "step/$id") {
        val palette = LocalSpatialPalette.current
        val kind = when (record.kind) {
            "tool_use" -> R.string.spacepro_work_action
            "tool_result" -> R.string.spacepro_work_result
            "thinking" -> R.string.spacepro_work_thought
            "image" -> R.string.spacepro_work_image
            else -> R.string.spacepro_work_update
        }
        val title = listOfNotNull(
            stringResource(kind),
            step.name.takeIf(String::isNotBlank),
            if (step.isError) stringResource(R.string.spacepro_work_failed) else null,
        ).joinToString(" · ")
        Text(
            text = title,
            color = if (step.isError) palette.dangerAccent else palette.strongAccentInk,
            style = spatialMetaStyle().copy(fontWeight = FontWeight.SemiBold),
            modifier = Modifier.padding(top = SpatialTokens.GapCozy, bottom = SpatialTokens.TightGap),
        )
        if (record.kind == "image") image(record)
        record.toolInput?.let { input ->
            Text(text = remember(input) { input.toString() }, style = spatialMetaStyle(), color = palette.primaryInk)
        }
    }
    // Compose a screenful of a long command result at a time, including everything after the first 180 characters.
    if (step.detail.isNotEmpty()) {
        items(count = 1 + (step.detail.length - 1) / WORK_CHUNK, key = { "body/$it/$id" }) { chunk ->
            Text(
                text = remember(step.detail, chunk) { workTextChunk(step.detail, chunk) },
                style = spatialBodyStyle(),
                color = LocalSpatialPalette.current.primaryInk,
            )
        }
    }
    if (request != null && record.fullSize != null) {
        item(key = "full/$id") {
            WorkReadAction(request, read) { pages[request] = it }
        }
    }
}

internal const val WORK_CHUNK = 2_048

internal fun workTextChunk(raw: String, index: Int): String {
    fun boundary(offset: Int): Int = when {
        offset >= raw.length -> raw.length
        offset > 0 && raw[offset].isLowSurrogate() && raw[offset - 1].isHighSurrogate() -> offset - 1
        else -> offset
    }
    return raw.substring(boundary(index * WORK_CHUNK), boundary((index + 1) * WORK_CHUNK))
}

@Composable
private fun WorkReadAction(
    request: SpatialWorkRead,
    read: suspend (SpatialWorkRead) -> SpatialWorkPage?,
    onLoaded: (SpatialWorkPage) -> Unit,
) {
    var loading by remember(request) { mutableStateOf(request is SpatialWorkRead.Range && request.fromSeq == request.anchor.seq) }
    var failed by remember(request) { mutableStateOf(false) }
    val palette = LocalSpatialPalette.current
    if (loading) {
        Text(stringResource(R.string.spacepro_work_loading), color = palette.secondaryInk, style = spatialMetaStyle())
        LaunchedEffect(request) {
            val result = read(request)
            loading = false
            if (result == null) failed = true else onLoaded(result)
        }
    } else {
        if (failed) Text(stringResource(R.string.spacepro_work_unavailable), color = palette.dangerAccent, style = spatialMetaStyle())
        val action = when {
            failed -> R.string.spacepro_retry
            request is SpatialWorkRead.Full -> R.string.spacepro_work_full
            else -> R.string.spacepro_work_more
        }
        SpatialGitPillButton(label = stringResource(action), onClick = { loading = true })
    }
}
