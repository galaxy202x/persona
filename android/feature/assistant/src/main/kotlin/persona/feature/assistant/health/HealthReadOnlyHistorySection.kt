package persona.feature.assistant.health

import android.provider.DocumentsContract
import androidx.activity.compose.rememberLauncherForActivityResult
import androidx.activity.result.contract.ActivityResultContracts
import androidx.compose.foundation.layout.Arrangement
import androidx.compose.foundation.layout.Column
import androidx.compose.foundation.layout.Row
import androidx.compose.foundation.layout.fillMaxWidth
import androidx.compose.foundation.layout.padding
import androidx.compose.foundation.lazy.LazyListScope
import androidx.compose.foundation.lazy.itemsIndexed
import androidx.compose.material3.Text
import androidx.compose.runtime.Composable
import androidx.compose.runtime.LaunchedEffect
import androidx.compose.runtime.collectAsState
import androidx.compose.runtime.getValue
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.remember
import androidx.compose.runtime.rememberCoroutineScope
import androidx.compose.runtime.saveable.rememberSaveable
import androidx.compose.runtime.setValue
import androidx.compose.runtime.staticCompositionLocalOf
import androidx.compose.ui.Alignment
import androidx.compose.ui.Modifier
import androidx.compose.ui.platform.LocalContext
import androidx.compose.ui.platform.LocalResources
import androidx.compose.ui.platform.testTag
import androidx.compose.ui.res.stringResource
import androidx.compose.ui.text.style.TextOverflow
import java.io.OutputStream
import java.text.DecimalFormat
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.launch
import kotlinx.coroutines.withContext
import persona.core.designsystem.InlineTone
import persona.core.designsystem.JButton
import persona.core.designsystem.JButtonKind
import persona.core.designsystem.JButtonSize
import persona.core.designsystem.JCard
import persona.core.designsystem.JDivider
import persona.core.designsystem.JEmptyState
import persona.core.designsystem.JInlineStatus
import persona.core.designsystem.JLoading
import persona.core.designsystem.JNotice
import persona.core.designsystem.JSectionHeader
import persona.core.designsystem.JSegment
import persona.core.designsystem.JSegmented
import persona.core.designsystem.JTag
import persona.core.designsystem.PersonaTheme
import persona.core.designsystem.Status
import persona.core.designsystem.Tokens
import persona.core.designsystem.Tone
import persona.core.designsystem.failureReasonText
import persona.core.designsystem.icons.PersonaIcons
import persona.feature.assistant.R

/**
 * Optional host/test hook to receive a streaming Health history NDJSON export without opening the
 * Android system document picker. [stream] writes directly to the caller's [OutputStream] on `Dispatchers.IO`
 * and returns bounded summary metadata. Null uses `ActivityResultContracts.CreateDocument`.
 */
val LocalHealthHistoryExportSaver = staticCompositionLocalOf<
    (suspend (HealthHistoryDataset, stream: suspend (OutputStream) -> HealthHistoryExportResult) -> HealthHistoryExportResult)?
> { null }

internal class HealthReadOnlyHistoryBindings(
    val state: HealthReadOnlyHistoryState,
    val exportStatus: String?,
    val onSelectDataset: (HealthHistoryDataset) -> Unit,
    val onRetry: () -> Unit,
    val onLoadMore: () -> Unit,
    val onExport: () -> Unit,
)

@Composable
internal fun rememberHealthReadOnlyHistoryBindings(
    api: HealthReadOnlyHistoryApi?,
    hubScope: String,
    manager: String? = null,
    defaultManager: String? = null,
    unsupportedScopes: MutableSet<String> = remember(api) { mutableSetOf() },
): HealthReadOnlyHistoryBindings? {
    if (api == null) return null
    val context = LocalContext.current
    val resources = LocalResources.current
    val scope = rememberCoroutineScope()
    val exportSaverOverride = LocalHealthHistoryExportSaver.current
    val controller = remember(api, unsupportedScopes) {
        HealthReadOnlyHistoryController(
            api = api,
            unsupportedScopes = unsupportedScopes,
            formatError = { error -> failureReasonText(error).resolve(resources) },
        )
    }
    val state by controller.state.collectAsState()
    // Saved so an Activity recreation while the SAF picker is open still knows which dataset the
    // user asked to export. A plain remember would be lost and the callback could otherwise export
    // the controller's reset default dataset (#41744).
    var pendingExportDatasetSlug by rememberSaveable { mutableStateOf<String?>(null) }
    // Do not key this on state.dataset: a restored SAF result re-selects the saved dataset in the
    // same callback that later writes the saved banner, and re-creating the state there would make
    // the async write land in an unobserved instance. Dataset switches clear it explicitly in
    // onSelectDataset; scope/controller changes reset it via the keys below.
    var exportStatus by remember(controller, hubScope) { mutableStateOf<String?>(null) }

    val saveDocument = rememberLauncherForActivityResult(
        contract = ActivityResultContracts.CreateDocument("application/x-ndjson"),
    ) { uri ->
        val expectedDataset = pendingExportDatasetSlug
            ?.let { slug -> HealthHistoryDataset.entries.firstOrNull { it.slug == slug } }
        pendingExportDatasetSlug = null
        if (uri == null || expectedDataset == null) {
            // User cancelled, or the pending intent was lost across recreation: never guess and
            // export the controller's current (possibly reset) dataset.
            return@rememberLauncherForActivityResult
        }
        // Recreation rebuilds the controller on its default dataset. The registry can redeliver
        // the pending result while the launcher registers, before the post-restore LaunchedEffect
        // binds scope. Bind synchronously here so that later effect sees the same identity and does
        // not bump the export generation out from under this export; re-select the saved target so
        // the stream matches exactly the dataset chosen before opening the picker.
        controller.bindScope(hubScope, manager = manager, defaultManager = defaultManager)
        controller.selectDataset(expectedDataset)
        scope.launch {
            val result = controller.exportCurrent { writeTo ->
                withContext(Dispatchers.IO) {
                    val stream = context.contentResolver.openOutputStream(uri)
                        ?: error("Unable to open destination")
                    try {
                        stream.use { output -> writeTo(output) }
                    } catch (error: Throwable) {
                        try {
                            DocumentsContract.deleteDocument(context.contentResolver, uri)
                        } catch (_: Exception) {
                            // Best-effort cleanup of a partial SAF document after a failed stream.
                        }
                        throw error
                    }
                }
            } ?: return@launch
            exportStatus = resources.getString(R.string.assistant_health_records_export_saved, result.filename)
        }
    }

    LaunchedEffect(controller, hubScope, manager, defaultManager) {
        controller.bindScope(hubScope, manager = manager, defaultManager = defaultManager)
        controller.loadInitial()
    }

    return HealthReadOnlyHistoryBindings(
        state = state,
        exportStatus = exportStatus,
        onSelectDataset = { dataset ->
            if (controller.selectDataset(dataset)) {
                exportStatus = null
                scope.launch { controller.loadInitial() }
            }
        },
        onRetry = {
            scope.launch { controller.loadInitial() }
        },
        onLoadMore = {
            scope.launch { controller.loadMore() }
        },
        onExport = {
            val targetDataset = controller.state.value.dataset
            if (controller.state.value.unsupported || controller.state.value.exporting) return@HealthReadOnlyHistoryBindings
            exportStatus = null
            if (exportSaverOverride != null) {
                scope.launch {
                    val result = controller.exportCurrent { writeTo ->
                        exportSaverOverride(targetDataset, writeTo)
                    } ?: return@launch
                    exportStatus = resources.getString(
                        R.string.assistant_health_records_export_ready,
                        result.filename,
                        result.recordCount,
                    )
                }
            } else {
                pendingExportDatasetSlug = targetDataset.slug
                saveDocument.launch(HealthHistoryContract.defaultExportFilename(targetDataset))
            }
        },
    )
}

/**
 * Permanent host-owned Health read-only history & export section mounted inside a LazyColumn.
 */
internal fun LazyListScope.healthReadOnlyHistoryItems(bindings: HealthReadOnlyHistoryBindings) {
    val state = bindings.state
    if (state.unsupported) return
    val datasets = HealthHistoryDataset.entries

    item(key = "health-records-header") {
        Row(
            modifier = Modifier
                .fillMaxWidth()
                .padding(top = Tokens.Space.l),
            verticalAlignment = Alignment.CenterVertically,
            horizontalArrangement = Arrangement.SpaceBetween,
        ) {
            JSectionHeader(
                title = stringResource(R.string.assistant_health_records_section),
                count = state.rows.size.takeIf { it > 0 },
                modifier = Modifier.weight(1f),
            )
            JButton(
                text = stringResource(
                    if (state.exporting) R.string.assistant_health_records_exporting
                    else R.string.assistant_health_records_export,
                ),
                onClick = bindings.onExport,
                modifier = Modifier.testTag("health-records-export"),
                kind = JButtonKind.Secondary,
                size = JButtonSize.Small,
                icon = PersonaIcons.share,
                enabled = !state.exporting && (state.loaded || state.rows.isNotEmpty()),
                loading = state.exporting,
            )
        }
    }

    item(key = "health-records-tabs") {
        val segments = listOf(
            JSegment(stringResource(R.string.assistant_health_records_dataset_intake)),
            JSegment(stringResource(R.string.assistant_health_records_dataset_strength)),
            JSegment(stringResource(R.string.assistant_health_records_dataset_samples)),
        )
        JSegmented(
            options = segments,
            selected = datasets.indexOf(state.dataset).coerceAtLeast(0),
            onSelect = { index -> datasets.getOrNull(index)?.let(bindings.onSelectDataset) },
            modifier = Modifier
                .fillMaxWidth()
                .padding(vertical = Tokens.Space.s)
                .testTag("health-records-dataset-tabs"),
            compact = true,
        )
    }

    val hasExportBanner = state.exportError != null || bindings.exportStatus != null
    if (hasExportBanner) {
        val failed = state.exportError != null
        item(key = "health-records-export-status") {
            val exportMessage = state.exportError?.let { stringResource(R.string.assistant_health_records_export_failed, it) }
                ?: bindings.exportStatus.orEmpty()
            JInlineStatus(
                text = exportMessage,
                modifier = Modifier
                    .padding(bottom = Tokens.Space.s)
                    .testTag("health-records-export-status"),
                tone = if (failed) InlineTone.Failed else InlineTone.Done,
            )
        }
    }

    when {
        state.loading && state.rows.isEmpty() -> item(key = "health-records-loading") {
            Column(
                modifier = Modifier
                    .fillMaxWidth()
                    .padding(vertical = Tokens.Space.m)
                    .testTag("health-records-loading"),
                verticalArrangement = Arrangement.spacedBy(Tokens.Space.xs),
            ) {
                JLoading()
                Text(
                    text = stringResource(R.string.assistant_health_records_loading),
                    style = PersonaTheme.type.caption,
                    color = PersonaTheme.palette.ink3,
                )
            }
        }

        state.error != null && state.rows.isEmpty() -> item(key = "health-records-error") {
            JNotice(
                text = stringResource(R.string.assistant_health_records_load_failed, state.error),
                modifier = Modifier
                    .padding(vertical = Tokens.Space.s)
                    .testTag("health-records-error"),
                status = Status.NeedsYou,
                icon = PersonaIcons.error,
                actionLabel = stringResource(R.string.assistant_health_records_retry),
                onAction = bindings.onRetry,
            )
        }

        state.rows.isEmpty() -> item(key = "health-records-empty") {
            JEmptyState(
                title = stringResource(R.string.assistant_health_records_empty_title),
                description = stringResource(R.string.assistant_health_records_empty_body),
                modifier = Modifier.testTag("health-records-empty"),
                icon = PersonaIcons.health,
            )
        }

        else -> {
            if (state.error != null) {
                item(key = "health-records-inline-error") {
                    JInlineStatus(
                        text = stringResource(R.string.assistant_health_records_load_failed, state.error),
                        modifier = Modifier.padding(bottom = Tokens.Space.s),
                        tone = InlineTone.Failed,
                    )
                }
            }
            itemsIndexed(
                items = state.rows,
                key = { _, row -> "health-record/${state.dataset.slug}/${row.stableKey}" },
            ) { index, row ->
                HealthHistoryRecordCard(row = row, showDivider = index > 0)
            }
            if (state.hasMore) {
                item(key = "health-records-load-more") {
                    JButton(
                        text = stringResource(R.string.assistant_health_records_load_more),
                        onClick = bindings.onLoadMore,
                        modifier = Modifier
                            .fillMaxWidth()
                            .padding(top = Tokens.Space.s)
                            .testTag("health-records-load-more"),
                        kind = JButtonKind.Secondary,
                        size = JButtonSize.Medium,
                        enabled = !state.loadingMore,
                        loading = state.loadingMore,
                    )
                }
            }
        }
    }
}

@Composable
private fun HealthHistoryRecordCard(row: HealthHistoryRow, showDivider: Boolean) {
    val palette = PersonaTheme.palette
    val summary = formatRecordSummary(row)
    Column(modifier = Modifier.fillMaxWidth()) {
        if (showDivider) JDivider(Modifier.padding(vertical = Tokens.Space.xs))
        JCard(modifier = Modifier.fillMaxWidth().testTag("health-record-item")) {
            Row(
                modifier = Modifier.fillMaxWidth(),
                horizontalArrangement = Arrangement.SpaceBetween,
                verticalAlignment = Alignment.CenterVertically,
            ) {
                Text(
                    text = summary.title,
                    style = PersonaTheme.type.headline,
                    color = palette.ink,
                    maxLines = 1,
                    overflow = TextOverflow.Ellipsis,
                    modifier = Modifier.weight(1f),
                )
                summary.value?.let { valueText ->
                    Text(
                        text = valueText,
                        style = PersonaTheme.type.callout,
                        color = palette.accent,
                        maxLines = 1,
                        overflow = TextOverflow.Ellipsis,
                        modifier = Modifier.padding(start = Tokens.Space.s),
                    )
                }
            }
            summary.detail?.let { detailText ->
                Text(
                    text = detailText,
                    style = PersonaTheme.type.callout,
                    color = palette.ink2,
                    modifier = Modifier.padding(top = Tokens.Space.xxs),
                )
            }
            Row(
                modifier = Modifier
                    .fillMaxWidth()
                    .padding(top = Tokens.Space.xs),
                horizontalArrangement = Arrangement.spacedBy(Tokens.Space.xs),
                verticalAlignment = Alignment.CenterVertically,
            ) {
                summary.timestamp?.let { ts ->
                    Text(
                        text = ts,
                        style = PersonaTheme.type.caption,
                        color = palette.ink3,
                        maxLines = 1,
                        overflow = TextOverflow.Ellipsis,
                        modifier = Modifier.weight(1f, fill = false),
                    )
                }
                if (summary.warmup) {
                    JTag(stringResource(R.string.assistant_health_records_warmup), tone = Tone.Neutral)
                }
                if (summary.deleted) {
                    JTag(stringResource(R.string.assistant_health_records_deleted), tone = Tone.Caution)
                }
            }
        }
    }
}

private data class RecordSummary(
    val title: String,
    val value: String?,
    val detail: String?,
    val timestamp: String?,
    val warmup: Boolean = false,
    val deleted: Boolean = false,
)

@Composable
private fun formatRecordSummary(row: HealthHistoryRow): RecordSummary = when (row) {
    is HealthIntakeHistoryRow -> RecordSummary(
        title = row.kind.ifBlank { stringResource(R.string.assistant_health_records_intake_fallback) }
            .replace('_', ' ')
            .replaceFirstChar { if (it.isLowerCase()) it.titlecase() else it.toString() },
        value = formatCompactNumber(row.amount),
        detail = row.note.takeIf { it.isNotBlank() },
        timestamp = row.at.ifBlank { row.createdAt }.takeIf { it.isNotBlank() },
        deleted = !row.deletedAt.isNullOrBlank(),
    )

    is HealthStrengthHistoryRow -> RecordSummary(
        title = row.exerciseName.ifBlank { row.exercise }
            .ifBlank { stringResource(R.string.assistant_health_records_strength_fallback) },
        value = stringResource(
            R.string.assistant_health_records_reps_format,
            formatCompactNumber(row.weight),
            row.reps,
        ),
        detail = null,
        timestamp = row.at.ifBlank { row.createdAt }.takeIf { it.isNotBlank() },
        warmup = row.warmup,
        deleted = !row.deletedAt.isNullOrBlank(),
    )

    is HealthArchiveSampleHistoryRow -> {
        val valueText = when {
            !row.valueLabel.isNullOrBlank() -> row.valueLabel
            row.value != null -> listOfNotNull(
                formatCompactNumber(row.value),
                row.unit.takeIf { it.isNotBlank() },
            ).joinToString(" ")
            else -> null
        }
        val sourceText = row.sourceName.ifBlank { row.sourceBundleId }.takeIf { it.isNotBlank() }
        RecordSummary(
            title = HealthHistoryContract.formatSampleType(row.type)
                .ifBlank { stringResource(R.string.assistant_health_records_sample_fallback) },
            value = valueText,
            detail = sourceText,
            timestamp = row.start?.takeIf { it.isNotBlank() } ?: row.receivedAt?.takeIf { it.isNotBlank() },
            deleted = row.op == "delete" || !row.deletedAt.isNullOrBlank(),
        )
    }
}

private fun formatCompactNumber(value: Double): String {
    if (!value.isFinite()) return "0"
    val formatter = DecimalFormat("0.##")
    return formatter.format(value)
}
