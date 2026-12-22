package persona.core.designsystem

import androidx.compose.foundation.Image
import androidx.compose.foundation.background
import androidx.compose.foundation.border
import androidx.compose.foundation.clickable
import androidx.compose.foundation.layout.Arrangement
import androidx.compose.foundation.layout.Box
import androidx.compose.foundation.layout.Column
import androidx.compose.foundation.layout.Row
import androidx.compose.foundation.layout.Spacer
import androidx.compose.foundation.layout.fillMaxSize
import androidx.compose.foundation.layout.fillMaxWidth
import androidx.compose.foundation.layout.height
import androidx.compose.foundation.layout.heightIn
import androidx.compose.foundation.layout.padding
import androidx.compose.foundation.layout.size
import androidx.compose.material3.Text
import androidx.compose.runtime.Composable
import androidx.compose.runtime.Immutable
import androidx.compose.runtime.LaunchedEffect
import androidx.compose.runtime.getValue
import androidx.compose.runtime.mutableStateMapOf
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.remember
import androidx.compose.runtime.setValue
import androidx.compose.ui.Alignment
import androidx.compose.ui.Modifier
import androidx.compose.ui.draw.clip
import androidx.compose.ui.graphics.ImageBitmap
import androidx.compose.ui.graphics.asImageBitmap
import androidx.compose.ui.layout.ContentScale
import androidx.compose.ui.platform.LocalUriHandler
import androidx.compose.ui.platform.testTag
import androidx.compose.ui.res.stringResource
import androidx.compose.ui.semantics.Role
import androidx.compose.ui.text.font.FontWeight
import androidx.compose.ui.text.style.TextOverflow
import kotlinx.coroutines.CancellationException
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.withContext
import persona.core.contracts.DecisionVisualEvidence
import persona.core.contracts.MAX_DECISION_VISUAL_SCREENSHOTS
import persona.core.contracts.ParsedDecisionImagePath
import persona.core.contracts.generated.TodoCardLink
import persona.core.contracts.parseDecisionImagePath
import persona.core.contracts.safeCausalTraceUrl
import persona.core.designsystem.icons.PersonaIcons
import persona.core.domain.tasks.TodoImagesSource

private const val THUMB_MAX_SIDE_PX = 720

@Immutable
data class DecisionVisualScreenshotEntry(
    val index: Int,
    val label: String?,
    val caption: String?,
    val parsedImage: ParsedDecisionImagePath?,
    val externalPreviewUrl: String?,
    val unavailable: Boolean,
    val rejectedReason: String?,
)

@Immutable
data class DecisionVisualMetricEntry(
    val metric: String,
    val before: String,
    val after: String,
    val delta: String?,
    val tone: Tone,
)

@Immutable
data class DecisionVisualEvidenceModel(
    val screenshots: List<DecisionVisualScreenshotEntry>,
    val metrics: List<DecisionVisualMetricEntry>,
    val links: List<TodoCardLink>,
) {
    val isEmpty: Boolean
        get() = screenshots.isEmpty() && metrics.isEmpty() && links.isEmpty()
}

/**
 * Pure projection of [DecisionVisualEvidence] into bounded, validated view entries:
 * caps screenshots to [MAX_DECISION_VISUAL_SCREENSHOTS], validates every Hub-relative `image_url` against [todoId],
 * sanitizes optional external `preview_url`s, and maps metric statuses to design-system [Tone]s.
 */
fun projectDecisionVisualEvidence(
    todoId: String,
    evidence: DecisionVisualEvidence?,
): DecisionVisualEvidenceModel {
    if (evidence == null) {
        return DecisionVisualEvidenceModel(emptyList(), emptyList(), emptyList())
    }
    val screenshots = evidence.screenshots
        .take(MAX_DECISION_VISUAL_SCREENSHOTS)
        .mapIndexed { index, shot ->
            val rejected = shot.rejectedReason?.trim()?.takeIf(String::isNotEmpty)
            val parsed = if (shot.unavailable || rejected != null) {
                null
            } else {
                parseDecisionImagePath(shot.imageUrl, expectedTodoId = todoId)
            }
            val preview = if (shot.unavailable || rejected != null) {
                null
            } else {
                safeCausalTraceUrl(shot.previewUrl)
            }
            DecisionVisualScreenshotEntry(
                index = index,
                label = shot.label?.trim()?.takeIf(String::isNotEmpty),
                caption = shot.caption?.trim()?.takeIf(String::isNotEmpty),
                parsedImage = parsed,
                externalPreviewUrl = preview,
                unavailable = shot.unavailable || rejected != null || (parsed == null && preview == null),
                rejectedReason = rejected,
            )
        }
    val metrics = evidence.metrics.mapNotNull { row ->
        val name = row.metric.trim()
        val before = row.before.trim()
        val after = row.after.trim()
        val delta = row.delta?.trim()?.takeIf(String::isNotEmpty)
        if (name.isEmpty() && before.isEmpty() && after.isEmpty()) {
            null
        } else {
            DecisionVisualMetricEntry(
                metric = name,
                before = before,
                after = after,
                delta = delta,
                tone = metricStatusTone(row.status),
            )
        }
    }
    val links = evidence.links.filter { safeCausalTraceUrl(it.url) != null }
    return DecisionVisualEvidenceModel(
        screenshots = screenshots,
        metrics = metrics,
        links = links,
    )
}

internal fun metricStatusTone(status: String?): Tone = when (status?.trim()?.lowercase()) {
    "improved", "pass" -> Tone.Positive
    "regressed", "fail" -> Tone.Danger
    "warn" -> Tone.Caution
    else -> Tone.Neutral
}

private sealed interface ShotBitmapState {
    data object Loading : ShotBitmapState
    data class Ready(val bitmap: ImageBitmap) : ShotBitmapState
    data object Failed : ShotBitmapState
}

/**
 * Reusable visual evidence strip for decision cards across chat, task detail, and Overview (#38512).
 * Loads Hub-served private decision screenshots via [loadImageBytes] or [todoImages] with tap-to-zoom [ImageViewer],
 * shows explicit unavailable/rejected markers, and lightly renders [DecisionVisualEvidence.metrics] and [DecisionVisualEvidence.links].
 */
@Composable
fun DecisionVisualEvidenceSection(
    todoId: String,
    evidence: DecisionVisualEvidence?,
    modifier: Modifier = Modifier,
    manager: String? = null,
    todoImages: TodoImagesSource? = null,
    loadImageBytes: (suspend (todoId: String, imageId: String, manager: String?) -> ByteArray)? = null,
    testTagPrefix: String = "decision-visual-evidence",
) {
    val model = remember(todoId, evidence) { projectDecisionVisualEvidence(todoId, evidence) }
    if (model.isEmpty) return

    val effectiveLoader: (suspend (String, String, String?) -> ByteArray)? = remember(todoImages, loadImageBytes) {
        loadImageBytes ?: todoImages?.let { source ->
            { id, imageId, mgr -> source.todoImageBytes(id, imageId, mgr) }
        }
    }
    val sourceIdentity = remember(todoImages, loadImageBytes) {
        System.identityHashCode(loadImageBytes ?: todoImages)
    }
    val normalizedManager = manager?.trim().orEmpty()

    val palette = PersonaTheme.palette
    val type = PersonaTheme.type
    val uriHandler = LocalUriHandler.current

    val bitmapStates = remember(todoId, normalizedManager, sourceIdentity) {
        mutableStateMapOf<String, ShotBitmapState>()
    }
    val cachedBytes = remember(todoId, normalizedManager, sourceIdentity) {
        mutableStateMapOf<String, ByteArray>()
    }
    var viewerImageKey by remember(todoId, normalizedManager, sourceIdentity) {
        mutableStateOf<String?>(null)
    }

    val hubShots = remember(model.screenshots) {
        model.screenshots.filter { !it.unavailable && it.parsedImage != null }
    }
    val activeCacheKeys = remember(hubShots, sourceIdentity, normalizedManager) {
        hubShots.mapNotNull { entry ->
            entry.parsedImage?.let { parsed ->
                val resolvedManager = parsed.manager ?: normalizedManager.takeIf(String::isNotEmpty)
                decisionImageCacheKey(sourceIdentity, resolvedManager, parsed.path)
            }
        }.toSet()
    }
    LaunchedEffect(bitmapStates, cachedBytes, activeCacheKeys) {
        bitmapStates.keys.toList().forEach { key ->
            if (key !in activeCacheKeys) bitmapStates.remove(key)
        }
        cachedBytes.keys.toList().forEach { key ->
            if (key !in activeCacheKeys) cachedBytes.remove(key)
        }
        if (viewerImageKey != null && viewerImageKey !in activeCacheKeys) {
            viewerImageKey = null
        }
    }

    Column(
        modifier = modifier
            .fillMaxWidth()
            .testTag(testTagPrefix),
        verticalArrangement = Arrangement.spacedBy(Tokens.Space.s),
    ) {
        if (model.screenshots.isNotEmpty()) {
            Column(
                modifier = Modifier
                    .fillMaxWidth()
                    .testTag("$testTagPrefix-screenshots"),
                verticalArrangement = Arrangement.spacedBy(Tokens.Space.xs),
            ) {
                Row(
                    verticalAlignment = Alignment.CenterVertically,
                    horizontalArrangement = Arrangement.spacedBy(Tokens.Space.xs),
                ) {
                    JIcon(
                        PersonaIcons.fileImage,
                        decorative = true,
                        size = Tokens.Size.markXS,
                        tint = palette.ink3,
                    )
                    Text(
                        text = stringResource(R.string.designsystem_decision_visual_screenshots),
                        style = type.micro.copy(fontWeight = FontWeight.SemiBold),
                        color = palette.ink3,
                    )
                }

                val rows = remember(model.screenshots) {
                    if (model.screenshots.size == 1) listOf(model.screenshots)
                    else model.screenshots.chunked(2)
                }
                rows.forEach { rowEntries ->
                    Row(
                        modifier = Modifier.fillMaxWidth(),
                        horizontalArrangement = Arrangement.spacedBy(Tokens.Space.s),
                    ) {
                        rowEntries.forEach { entry ->
                            Box(modifier = Modifier.weight(1f)) {
                                DecisionScreenshotTile(
                                    entry = entry,
                                    todoId = todoId,
                                    fallbackManager = manager,
                                    sourceIdentity = sourceIdentity,
                                    effectiveLoader = effectiveLoader,
                                    bitmapStates = bitmapStates,
                                    cachedBytes = cachedBytes,
                                    testTagPrefix = testTagPrefix,
                                    onOpenViewer = {
                                        entry.parsedImage?.let { parsed ->
                                            val resolvedManager = parsed.manager ?: normalizedManager.takeIf(String::isNotEmpty)
                                            viewerImageKey = decisionImageCacheKey(sourceIdentity, resolvedManager, parsed.path)
                                        }
                                    },
                                    onOpenExternalPreview = { url ->
                                        try {
                                            uriHandler.openUri(url)
                                        } catch (_: Exception) {
                                            // The device may have no app that can open this preview.
                                        }
                                    },
                                )
                            }
                        }
                        if (rows.size > 1 && rowEntries.size == 1) {
                            Spacer(modifier = Modifier.weight(1f))
                        }
                    }
                }
            }
        }

        if (model.metrics.isNotEmpty()) {
            DecisionVisualMetricsBlock(
                metrics = model.metrics,
                testTagPrefix = testTagPrefix,
            )
        }

        if (model.links.isNotEmpty()) {
            Box(modifier = Modifier.testTag("$testTagPrefix-links")) {
                TodoCardLinks(links = model.links)
            }
        }
    }

    val openKey = viewerImageKey
    if (openKey != null && hubShots.isNotEmpty() && effectiveLoader != null) {
        val viewerImages = hubShots.map { entry ->
            val parsed = entry.parsedImage!!
            val title = entry.label ?: stringResource(R.string.designsystem_decision_visual_screenshot_label, entry.index + 1)
            val resolvedManager = parsed.manager ?: manager?.trim()?.takeIf(String::isNotEmpty)
            val cacheKey = decisionImageCacheKey(sourceIdentity, resolvedManager, parsed.path)
            ViewerImage(
                key = cacheKey,
                description = entry.caption?.let { "$title — $it" } ?: title,
                load = {
                    cachedBytes[cacheKey] ?: effectiveLoader(todoId, parsed.imageId, resolvedManager).also { bytes ->
                        if (bytes.isNotEmpty()) cachedBytes[cacheKey] = bytes
                    }
                },
            )
        }
        val resolvedIndex = viewerImages.indexOfFirst { it.key == openKey }
        if (resolvedIndex >= 0) {
            ImageViewer(
                images = viewerImages,
                initialIndex = resolvedIndex,
                onDismiss = { viewerImageKey = null },
                onImageChange = { viewerImageKey = it },
            )
        }
    }
}

private fun decisionImageCacheKey(sourceIdentity: Int, resolvedManager: String?, path: String): String =
    "$sourceIdentity|${resolvedManager.orEmpty()}|$path"

@Composable
private fun DecisionScreenshotTile(
    entry: DecisionVisualScreenshotEntry,
    todoId: String,
    fallbackManager: String?,
    sourceIdentity: Int,
    effectiveLoader: (suspend (String, String, String?) -> ByteArray)?,
    bitmapStates: MutableMap<String, ShotBitmapState>,
    cachedBytes: MutableMap<String, ByteArray>,
    testTagPrefix: String,
    onOpenViewer: () -> Unit,
    onOpenExternalPreview: (String) -> Unit,
) {
    val palette = PersonaTheme.palette
    val type = PersonaTheme.type
    val shape = PersonaTheme.shapes.controlShape
    val fallbackLabel = stringResource(R.string.designsystem_decision_visual_screenshot_label, entry.index + 1)
    val displayLabel = entry.label ?: fallbackLabel

    val parsed = entry.parsedImage
    if (!entry.unavailable && parsed != null && effectiveLoader != null) {
        val resolvedManager = parsed.manager ?: fallbackManager?.trim()?.takeIf(String::isNotEmpty)
        val cacheKey = decisionImageCacheKey(sourceIdentity, resolvedManager, parsed.path)
        val state = bitmapStates[cacheKey] ?: ShotBitmapState.Loading
        LaunchedEffect(todoId, cacheKey, effectiveLoader, bitmapStates) {
            if (bitmapStates[cacheKey] is ShotBitmapState.Ready) return@LaunchedEffect
            bitmapStates[cacheKey] = ShotBitmapState.Loading
            val result = try {
                val bytes = cachedBytes[cacheKey]
                    ?: withContext(Dispatchers.IO) { effectiveLoader(todoId, parsed.imageId, resolvedManager) }
                if (bytes.isEmpty()) {
                    ShotBitmapState.Failed
                } else {
                    cachedBytes[cacheKey] = bytes
                    val bmp = withContext(Dispatchers.Default) {
                        decodePicture(bytes, maxSide = THUMB_MAX_SIDE_PX).asImageBitmap()
                    }
                    ShotBitmapState.Ready(bmp)
                }
            } catch (e: CancellationException) {
                throw e
            } catch (_: Throwable) {
                ShotBitmapState.Failed
            }
            bitmapStates[cacheKey] = result
        }

        Column(
            modifier = Modifier
                .fillMaxWidth()
                .testTag("$testTagPrefix-shot-${entry.index}"),
            verticalArrangement = Arrangement.spacedBy(Tokens.Space.xxs),
        ) {
            when (state) {
                is ShotBitmapState.Ready -> {
                    Box(
                        modifier = Modifier
                            .fillMaxWidth()
                            .height(Tokens.Size.box120)
                            .clip(shape)
                            .background(palette.sunken)
                            .border(Tokens.Size.line, palette.line, shape)
                            .clickable(
                                role = Role.Button,
                                onClickLabel = stringResource(R.string.designsystem_decision_visual_image_open),
                                onClick = onOpenViewer,
                            )
                            .testTag("$testTagPrefix-thumb-${entry.index}"),
                    ) {
                        Image(
                            bitmap = state.bitmap,
                            contentDescription = displayLabel,
                            contentScale = ContentScale.Crop,
                            modifier = Modifier.fillMaxSize(),
                        )
                    }
                }
                ShotBitmapState.Loading -> {
                    Box(
                        modifier = Modifier
                            .fillMaxWidth()
                            .height(Tokens.Size.box120)
                            .clip(shape)
                            .background(palette.sunken)
                            .border(Tokens.Size.line, palette.line, shape)
                            .testTag("$testTagPrefix-loading-${entry.index}"),
                        contentAlignment = Alignment.Center,
                    ) {
                        JSpinner(modifier = Modifier.size(Tokens.Size.iconXS))
                    }
                }
                ShotBitmapState.Failed -> {
                    DecisionUnavailableTile(
                        label = null,
                        rejectedReason = null,
                        testTag = "$testTagPrefix-unavailable-${entry.index}",
                    )
                }
            }
            DecisionScreenshotCaption(label = entry.label, caption = entry.caption)
        }
        return
    }

    val externalUrl = entry.externalPreviewUrl
    if (!entry.unavailable && externalUrl != null) {
        Column(
            modifier = Modifier
                .fillMaxWidth()
                .testTag("$testTagPrefix-shot-${entry.index}"),
            verticalArrangement = Arrangement.spacedBy(Tokens.Space.xxs),
        ) {
            Row(
                modifier = Modifier
                    .fillMaxWidth()
                    .heightIn(min = Tokens.MinTouch.android)
                    .clip(shape)
                    .background(palette.sunken)
                    .border(Tokens.Size.line, palette.line, shape)
                    .clickable(
                        role = Role.Button,
                        onClickLabel = stringResource(R.string.designsystem_decision_visual_preview_open),
                        onClick = { onOpenExternalPreview(externalUrl) },
                    )
                    .padding(horizontal = Tokens.Space.m, vertical = Tokens.Space.sm)
                    .testTag("$testTagPrefix-preview-${entry.index}"),
                verticalAlignment = Alignment.CenterVertically,
                horizontalArrangement = Arrangement.spacedBy(Tokens.Space.xs),
            ) {
                JIcon(
                    PersonaIcons.openExternal,
                    decorative = true,
                    size = Tokens.Size.markS,
                    tint = palette.accent,
                )
                Text(
                    text = entry.label ?: stringResource(R.string.designsystem_decision_visual_preview_open),
                    style = type.caption.copy(fontWeight = FontWeight.Medium),
                    color = palette.accent,
                    maxLines = 1,
                    overflow = TextOverflow.Ellipsis,
                    modifier = Modifier.weight(1f),
                )
            }
            if (entry.caption != null) {
                Text(
                    text = entry.caption,
                    style = type.micro,
                    color = palette.ink3,
                    maxLines = 2,
                    overflow = TextOverflow.Ellipsis,
                )
            }
        }
        return
    }

    Column(
        modifier = Modifier
            .fillMaxWidth()
            .testTag("$testTagPrefix-shot-${entry.index}"),
        verticalArrangement = Arrangement.spacedBy(Tokens.Space.xxs),
    ) {
        DecisionUnavailableTile(
            label = entry.label,
            rejectedReason = entry.rejectedReason,
            testTag = "$testTagPrefix-unavailable-${entry.index}",
        )
        if (entry.caption != null) {
            Text(
                text = entry.caption,
                style = type.micro,
                color = palette.ink3,
                maxLines = 2,
                overflow = TextOverflow.Ellipsis,
            )
        }
    }
}

@Composable
private fun DecisionUnavailableTile(
    label: String?,
    rejectedReason: String?,
    testTag: String,
) {
    val palette = PersonaTheme.palette
    val type = PersonaTheme.type
    val shape = PersonaTheme.shapes.controlShape
    val unavailableText = if (rejectedReason != null) {
        stringResource(R.string.designsystem_decision_visual_image_rejected, rejectedReason)
    } else {
        stringResource(R.string.designsystem_decision_visual_image_unavailable)
    }
    Column(
        modifier = Modifier
            .fillMaxWidth()
            .heightIn(min = Tokens.Size.box80)
            .clip(shape)
            .background(palette.sunken)
            .border(Tokens.Size.line, palette.line, shape)
            .padding(horizontal = Tokens.Space.m, vertical = Tokens.Space.s)
            .testTag(testTag),
        verticalArrangement = Arrangement.spacedBy(Tokens.Space.xs, Alignment.CenterVertically),
        horizontalAlignment = Alignment.CenterHorizontally,
    ) {
        JIcon(
            PersonaIcons.error,
            decorative = true,
            size = Tokens.Size.iconXS,
            tint = palette.ink3,
        )
        if (label != null) {
            Text(
                text = label,
                style = type.caption.copy(fontWeight = FontWeight.Medium),
                color = palette.ink2,
                maxLines = 1,
                overflow = TextOverflow.Ellipsis,
            )
        }
        Text(
            text = unavailableText,
            style = type.micro,
            color = palette.ink3,
            maxLines = 2,
            overflow = TextOverflow.Ellipsis,
        )
    }
}

@Composable
private fun DecisionScreenshotCaption(label: String?, caption: String?) {
    val palette = PersonaTheme.palette
    val type = PersonaTheme.type
    if (label != null) {
        Text(
            text = label,
            style = type.caption.copy(fontWeight = FontWeight.Medium),
            color = palette.ink2,
            maxLines = 1,
            overflow = TextOverflow.Ellipsis,
        )
    }
    if (caption != null) {
        Text(
            text = caption,
            style = type.micro,
            color = palette.ink3,
            maxLines = 2,
            overflow = TextOverflow.Ellipsis,
        )
    }
}

@Composable
private fun DecisionVisualMetricsBlock(
    metrics: List<DecisionVisualMetricEntry>,
    testTagPrefix: String,
) {
    val palette = PersonaTheme.palette
    val type = PersonaTheme.type
    val shape = PersonaTheme.shapes.controlShape
    Column(
        modifier = Modifier
            .fillMaxWidth()
            .clip(shape)
            .background(palette.sunken)
            .border(Tokens.Size.line, palette.line, shape)
            .padding(horizontal = Tokens.Space.m, vertical = Tokens.Space.sm)
            .testTag("$testTagPrefix-metrics"),
        verticalArrangement = Arrangement.spacedBy(Tokens.Space.xs),
    ) {
        Text(
            text = stringResource(R.string.designsystem_decision_visual_metrics),
            style = type.micro.copy(fontWeight = FontWeight.SemiBold),
            color = palette.ink3,
        )
        metrics.forEachIndexed { idx, row ->
            Row(
                modifier = Modifier
                    .fillMaxWidth()
                    .testTag("$testTagPrefix-metric-$idx"),
                verticalAlignment = Alignment.CenterVertically,
                horizontalArrangement = Arrangement.spacedBy(Tokens.Space.s),
            ) {
                if (row.metric.isNotEmpty()) {
                    Text(
                        text = row.metric,
                        style = type.caption.copy(fontWeight = FontWeight.Medium),
                        color = palette.ink,
                        maxLines = 1,
                        overflow = TextOverflow.Ellipsis,
                        modifier = Modifier.weight(1f),
                    )
                }
                val comparison = when {
                    row.before.isNotEmpty() && row.after.isNotEmpty() -> "${row.before} → ${row.after}"
                    row.after.isNotEmpty() -> row.after
                    else -> row.before
                }
                if (comparison.isNotEmpty()) {
                    Text(
                        text = comparison,
                        style = type.micro,
                        color = palette.ink2,
                        maxLines = 1,
                        overflow = TextOverflow.Ellipsis,
                    )
                }
                if (row.delta != null) {
                    JTag(text = row.delta, tone = row.tone)
                }
            }
        }
    }
}
