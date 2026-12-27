package persona.feature.settings

import androidx.compose.foundation.layout.Column
import androidx.compose.foundation.layout.Spacer
import androidx.compose.foundation.layout.fillMaxWidth
import androidx.compose.foundation.layout.height
import androidx.compose.foundation.layout.heightIn
import androidx.compose.foundation.rememberScrollState
import androidx.compose.foundation.verticalScroll
import androidx.compose.material3.Text
import androidx.compose.runtime.Composable
import androidx.compose.runtime.LaunchedEffect
import androidx.compose.runtime.getValue
import androidx.compose.runtime.key
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.remember
import androidx.compose.runtime.rememberCoroutineScope
import androidx.compose.runtime.rememberUpdatedState
import androidx.compose.runtime.setValue
import androidx.compose.ui.Modifier
import androidx.compose.ui.platform.testTag
import androidx.compose.ui.res.stringResource
import androidx.compose.ui.semantics.LiveRegionMode
import androidx.compose.ui.semantics.Role
import androidx.compose.ui.semantics.liveRegion
import androidx.compose.ui.semantics.semantics
import androidx.lifecycle.compose.collectAsStateWithLifecycle
import kotlinx.coroutines.launch
import persona.core.contracts.UIPlacementAccess
import persona.core.contracts.UIPlacementBatchEdit
import persona.core.contracts.UIPlacementEditResult
import persona.core.contracts.UIPlacementEditor
import persona.core.contracts.UIPlacementSnapshot
import persona.core.contracts.generated.UIPlacementClearTimelineOverride
import persona.core.contracts.generated.UIPlacementOp
import persona.core.contracts.generated.UIPlacementRevision
import persona.core.contracts.generated.UIPlacementScope
import persona.core.contracts.generated.UIPlacementSetTimelinePosition
import persona.core.contracts.generated.UIPlacementTakeOverTimeline
import persona.core.contracts.generated.UIPlacementTimelineBucket
import persona.core.contracts.generated.UIPlacementTimelineCatalogEntry
import persona.core.contracts.generated.UIPlacementTimelineClassID
import persona.core.contracts.generated.UIPlacementTimelineDisclosure
import persona.core.contracts.generated.UIPlacementTimelineGrouping
import persona.core.contracts.generated.UIPlacementTimelineLeaf
import persona.core.contracts.generated.UIPlacementTimelinePosition
import persona.core.contracts.generated.UIPlacementTimelineStyle
import persona.core.designsystem.GroupPosition
import persona.core.designsystem.JCheckbox
import persona.core.designsystem.JDialog
import persona.core.designsystem.JGroupItem
import persona.core.designsystem.JRow
import persona.core.designsystem.LocalWindowLayout
import persona.core.designsystem.PersonaTheme
import persona.core.designsystem.Tokens
import persona.core.domain.tasks.effectiveTimelineBucket
import persona.core.moduleapi.UIPlacementFormFactor

private val TimelineGlobalScope = UIPlacementScope("global")

private data class PendingTimelineTakeover(
    val scope: UIPlacementScope,
    val title: String,
    val beforeLabel: String,
    val afterLabel: String,
    val operations: List<UIPlacementOp>,
    val revision: UIPlacementRevision,
    val recommendationDigest: String,
)

private data class InactiveTimelineChoice(
    val key: String,
    val scope: UIPlacementScope,
    val classId: UIPlacementTimelineClassID? = null,
    val position: UIPlacementTimelinePosition? = null,
    val disclosure: UIPlacementTimelineDisclosure? = null,
    val grouping: UIPlacementTimelineGrouping? = null,
    val style: UIPlacementTimelineStyle? = null,
)

/**
 * Native Android timeline layout editor (#37328).
 *
 * Visible only when the Hub negotiates `ui_placements_timeline_v2` and advertises an Android timeline catalog.
 * Android currently renders only per-category inside/outside folding (scene options `initial_disclosure`,
 * `grouping`, and `style` are not yet supported on Android and are intentionally omitted).
 *
 * Reuses [PlacementStatusFeedback], [PlacementOptionGroup], and [PlacementChoiceSheet] from
 * `ConversationPlacementSettings.kt` for row rendering and choice selection. On the first edit while
 * `layout.timeline.adopted` is not yet true, a confirmation dialog explains that the public timeline layout applies
 * to all assistants, previews the pending edit and all inactive saved choices (with localized scope names), and
 * submits `take_over_timeline` as the first operation followed by the edit in one atomic PATCH.
 */
@Composable
fun TimelinePlacementSettings(
    editor: UIPlacementEditor,
    collapsible: Boolean = true,
) {
    val state = key(editor) { editor.state.collectAsStateWithLifecycle().value }
    val snapshot = state.snapshot ?: return
    val timelineRec = snapshot.recommendation.timeline ?: return
    if (!snapshot.timelineV2) return

    val catalog = remember(timelineRec) {
        timelineRec.catalog.filter { entry ->
            "android" in entry.hosts && entry.classId !is UIPlacementTimelineClassID.Unknown
        }
    }
    if (catalog.isEmpty()) return

    val form = if (LocalWindowLayout.current.regular) UIPlacementFormFactor.Regular else UIPlacementFormFactor.Compact
    val formScope = UIPlacementScope(if (form == UIPlacementFormFactor.Regular) "regular" else "compact")
    val scopeChain = remember(form) {
        listOf(form.clientScope, formScope, TimelineGlobalScope)
    }

    val title = stringResource(R.string.settings_layout_timeline_title)
    if (collapsible && !PlacementDisclosure(title)) return

    val adopted = snapshot.layout.timeline?.adopted == true
    val effectiveBucket = remember(snapshot, scopeChain) {
        effectiveTimelineBucket(snapshot.effectiveTimeline, scopeChain)
    }
    val effectivePositions = remember(snapshot, catalog, effectiveBucket) {
        resolveDisplayedPositions(catalog, effectiveBucket)
    }
    val inactiveChoices = remember(snapshot, adopted) {
        if (adopted) emptyList() else collectInactiveTimelineChoices(snapshot)
    }

    val coroutineScope = rememberCoroutineScope()
    val currentScope = rememberUpdatedState(form.clientScope)
    var editingClass by remember(editor, form) { mutableStateOf<UIPlacementTimelineClassID?>(null) }
    var pendingTakeover by remember(editor) { mutableStateOf<PendingTimelineTakeover?>(null) }
    var keepInactive by remember(pendingTakeover) { mutableStateOf(false) }
    var takeoverWriteFailure by remember(pendingTakeover) { mutableStateOf<Int?>(null) }
    var saving by remember(editor) { mutableStateOf(false) }
    var result by remember(editor) { mutableStateOf<UIPlacementEditResult?>(null) }
    val ready = state.access == UIPlacementAccess.Ready && !saving

    LaunchedEffect(snapshot.layout.revision, snapshot.recommendation.digest, adopted, form.clientScope, saving) {
        val pending = pendingTakeover ?: return@LaunchedEffect
        if (saving) return@LaunchedEffect
        val scopeChanged = form.clientScope != pending.scope
        val contextChanged = adopted ||
            snapshot.layout.revision != pending.revision ||
            snapshot.recommendation.digest != pending.recommendationDigest
        if (scopeChanged || contextChanged) {
            pendingTakeover = null
            takeoverWriteFailure = null
            if (!adopted && !scopeChanged) result = UIPlacementEditResult.Conflict
        }
    }

    fun submitOperations(operations: List<UIPlacementOp>) {
        val preview = editor.state.value.snapshot ?: return
        if (!ready || saving || operations.isEmpty()) return
        saving = true
        result = null
        coroutineScope.launch {
            try {
                result = editor.edit(preview, UIPlacementBatchEdit(operations))
            } finally {
                saving = false
            }
        }
    }

    fun submitTakeover(pending: PendingTimelineTakeover) {
        if (saving) return
        val preview = editor.state.value.snapshot
        if (preview == null || preview.layout.timeline?.adopted == true || currentScope.value != pending.scope) {
            pendingTakeover = null
            takeoverWriteFailure = null
            return
        }
        if (preview.layout.revision != pending.revision ||
            preview.recommendation.digest != pending.recommendationDigest
        ) {
            pendingTakeover = null
            takeoverWriteFailure = null
            result = UIPlacementEditResult.Conflict
            return
        }
        if (editor.state.value.access != UIPlacementAccess.Ready) {
            // Do not report a write failure when no write was sent; the dialog shows the page's access status copy.
            return
        }
        val takeover = UIPlacementTakeOverTimeline(
            revision = preview.layout.revision,
            recommendationDigest = preview.recommendation.digest,
            keepInactiveChoices = if (inactiveChoices.isEmpty()) null else keepInactive,
        )
        val ops = listOf(takeover) + pending.operations
        saving = true
        takeoverWriteFailure = null
        result = null
        coroutineScope.launch {
            val outcome = try {
                editor.edit(preview, UIPlacementBatchEdit(ops))
            } finally {
                saving = false
            }
            val latest = editor.state.value.snapshot
            val scopeChanged = currentScope.value != pending.scope
            val contextChanged = latest == null ||
                latest.layout.timeline?.adopted == true ||
                latest.layout.revision != pending.revision ||
                latest.recommendation.digest != pending.recommendationDigest
            when {
                outcome == UIPlacementEditResult.Saved -> {
                    result = UIPlacementEditResult.Saved
                    pendingTakeover = null
                    takeoverWriteFailure = null
                }
                scopeChanged -> {
                    result = outcome
                    pendingTakeover = null
                    takeoverWriteFailure = null
                }
                outcome == UIPlacementEditResult.Conflict || contextChanged -> {
                    result = UIPlacementEditResult.Conflict
                    pendingTakeover = null
                    takeoverWriteFailure = null
                }
                outcome == UIPlacementEditResult.Unavailable -> {
                    takeoverWriteFailure = R.string.settings_layout_unavailable
                }
                else -> {
                    takeoverWriteFailure = R.string.settings_layout_failed
                }
            }
        }
    }

    fun requestEdit(
        label: String,
        beforeLabel: String,
        afterLabel: String,
        operations: List<UIPlacementOp>,
    ) {
        if (!ready || operations.isEmpty()) return
        if (!adopted) {
            pendingTakeover = PendingTimelineTakeover(
                scope = form.clientScope,
                title = label,
                beforeLabel = beforeLabel,
                afterLabel = afterLabel,
                operations = operations,
                revision = snapshot.layout.revision,
                recommendationDigest = snapshot.recommendation.digest,
            )
            takeoverWriteFailure = null
        } else {
            submitOperations(operations)
        }
    }

    val resetOps = remember(snapshot, adopted, form) {
        if (!adopted) emptyList() else buildTimelinePositionResetOps(snapshot, form.clientScope)
    }

    Column {
        Text(
            stringResource(R.string.settings_layout_timeline_hint),
            style = PersonaTheme.type.callout,
            color = PersonaTheme.palette.ink2,
        )
        PlacementStatusFeedback(
            saving = saving,
            state = state,
            result = result,
            onRetry = editor::refresh,
        )
        val items = catalog.map { entry ->
            val position = effectivePositions[entry.classId] ?: entry.defaultPosition
            PlacementSectionItem(
                id = entry.classId.raw,
                title = timelineEditableClassLabel(entry.classId),
                value = timelineEditablePositionLabel(position),
                enabled = ready,
                onClick = { editingClass = entry.classId },
            )
        }
        val resetLabel = if (resetOps.isNotEmpty()) stringResource(R.string.settings_layout_restore_section) else null
        PlacementOptionGroup(
            items = items,
            ready = ready,
            resetLabel = resetLabel,
            onReset = if (resetOps.isNotEmpty()) ({ submitOperations(resetOps) }) else null,
        )
    }

    val activeClass = editingClass
    if (activeClass != null && ready) {
        val classTitle = timelineEditableClassLabel(activeClass)
        val currentPosition = effectivePositions[activeClass] ?: UIPlacementTimelinePosition.Outside
        val currentLabel = timelineEditablePositionLabel(currentPosition)
        val hasClientOverride = hasTimelinePositionOverride(snapshot, form.clientScope, activeClass)
        val insideLabel = timelineEditablePositionLabel(UIPlacementTimelinePosition.Inside)
        val outsideLabel = timelineEditablePositionLabel(UIPlacementTimelinePosition.Outside)
        PlacementChoiceSheet(
            title = classTitle,
            options = listOf(
                UIPlacementTimelinePosition.Inside to insideLabel,
                UIPlacementTimelinePosition.Outside to outsideLabel,
            ).map { (choice, label) ->
                PlacementChoiceOption(
                    label = label,
                    checked = currentPosition == choice,
                    enabled = currentPosition != choice || (adopted && hasClientOverride),
                    onSelect = {
                        val op = UIPlacementSetTimelinePosition(
                            scope = form.clientScope,
                            classId = activeClass,
                            position = choice,
                        )
                        requestEdit(classTitle, currentLabel, label, listOf(op))
                    },
                )
            },
            onDismiss = { editingClass = null },
            restoreEnabled = if (adopted) hasClientOverride else null,
            onRestore = if (adopted) {
                {
                    submitOperations(
                        listOf(
                            UIPlacementClearTimelineOverride(
                                scope = form.clientScope,
                                leaf = UIPlacementTimelineLeaf.Position,
                                classId = activeClass,
                            ),
                        ),
                    )
                }
            } else null,
        )
    }

    val pending = pendingTakeover
    if (pending != null) {
        JDialog(
            onDismiss = { if (!saving) pendingTakeover = null },
            title = stringResource(R.string.settings_layout_timeline_takeover_title),
            text = stringResource(R.string.settings_layout_timeline_takeover_body),
            content = {
                Column(
                    Modifier.fillMaxWidth().heightIn(max = Tokens.Size.box280)
                        .verticalScroll(rememberScrollState()),
                ) {
                    Text(
                        stringResource(
                            R.string.settings_layout_timeline_takeover_preview,
                            pending.title,
                            pending.beforeLabel,
                            pending.afterLabel,
                        ),
                        style = PersonaTheme.type.callout,
                        color = PersonaTheme.palette.ink,
                    )
                    if (inactiveChoices.isNotEmpty()) {
                        Spacer(Modifier.height(Tokens.Space.m))
                        Text(
                            stringResource(
                                R.string.settings_layout_timeline_takeover_inactive_heading,
                                inactiveChoices.size,
                            ),
                            style = PersonaTheme.type.callout,
                            color = PersonaTheme.palette.ink2,
                        )
                        Spacer(Modifier.height(Tokens.Space.s))
                        inactiveChoices.forEach { item ->
                            Text(
                                inactiveChoiceSummary(item),
                                style = PersonaTheme.type.callout,
                                color = PersonaTheme.palette.ink2,
                            )
                        }
                        Spacer(Modifier.height(Tokens.Space.s))
                        JGroupItem(GroupPosition.Single) {
                            JRow(
                                stringResource(R.string.settings_layout_timeline_takeover_keep_inactive),
                                modifier = Modifier.testTag("timeline-keep-inactive-row"),
                                titleLines = 2,
                                chevron = false,
                                role = Role.Checkbox,
                                enabled = !saving,
                                onClick = { if (!saving) keepInactive = !keepInactive },
                                trailing = {
                                    JCheckbox(
                                        keepInactive,
                                        null,
                                        enabled = !saving,
                                        modifier = Modifier.testTag("timeline-keep-inactive-checkbox"),
                                    )
                                },
                            )
                        }
                    }
                    val accessMessage = if (saving) null else placementAccessStatusMessage(state.access)
                    val dialogMessage = accessMessage ?: takeoverWriteFailure
                    dialogMessage?.let { messageRes ->
                        Spacer(Modifier.height(Tokens.Space.s))
                        Text(
                            stringResource(messageRes),
                            modifier = Modifier
                                .semantics { liveRegion = LiveRegionMode.Polite }
                                .testTag("timeline-takeover-error"),
                            style = PersonaTheme.type.callout,
                            color = if (accessMessage != null) PersonaTheme.palette.ink2 else PersonaTheme.palette.danger.text,
                        )
                    }
                }
            },
            confirm = stringResource(R.string.settings_layout_timeline_takeover_confirm) to {
                submitTakeover(pending)
            },
            confirmEnabled = !saving && state.access == UIPlacementAccess.Ready,
            confirmLoading = saving,
            dismissEnabled = !saving,
        )
    }
}

private fun resolveDisplayedPositions(
    catalog: List<UIPlacementTimelineCatalogEntry>,
    effectiveBucket: UIPlacementTimelineBucket?,
): Map<UIPlacementTimelineClassID, UIPlacementTimelinePosition> {
    val result = LinkedHashMap<UIPlacementTimelineClassID, UIPlacementTimelinePosition>()
    for (item in catalog) {
        result[item.classId] = item.defaultPosition
    }
    for (entry in effectiveBucket?.entries.orEmpty()) {
        val position = entry.position
        if (position != null && position !is UIPlacementTimelinePosition.Unknown) {
            result[entry.classId] = position
        }
    }
    return result
}

private fun collectInactiveTimelineChoices(snapshot: UIPlacementSnapshot): List<InactiveTimelineChoice> {
    val overrides = snapshot.layout.timeline?.overrides.orEmpty()
    return buildList {
        for (bucket in overrides) {
            bucket.entries.orEmpty().forEach { entry ->
                val position = entry.position
                if (position != null) {
                    add(
                        InactiveTimelineChoice(
                            key = "${bucket.scope.raw}:${entry.classId.raw}",
                            scope = bucket.scope,
                            classId = entry.classId,
                            position = position,
                        ),
                    )
                }
            }
            bucket.initialDisclosure?.let {
                add(InactiveTimelineChoice(key = "${bucket.scope.raw}:disclosure", scope = bucket.scope, disclosure = it))
            }
            bucket.grouping?.let {
                add(InactiveTimelineChoice(key = "${bucket.scope.raw}:grouping", scope = bucket.scope, grouping = it))
            }
            bucket.style?.let {
                add(InactiveTimelineChoice(key = "${bucket.scope.raw}:style", scope = bucket.scope, style = it))
            }
        }
    }
}

private fun hasTimelinePositionOverride(
    snapshot: UIPlacementSnapshot,
    clientScope: UIPlacementScope,
    classId: UIPlacementTimelineClassID,
): Boolean = snapshot.layout.timeline?.overrides.orEmpty().any { bucket ->
    bucket.scope == clientScope && bucket.entries.orEmpty().any { it.classId == classId && it.position != null }
}

private fun buildTimelinePositionResetOps(
    snapshot: UIPlacementSnapshot,
    clientScope: UIPlacementScope,
): List<UIPlacementOp> {
    val seen = LinkedHashSet<UIPlacementTimelineClassID>()
    return buildList {
        for (bucket in snapshot.layout.timeline?.overrides.orEmpty()) {
            if (bucket.scope != clientScope) continue
            for (entry in bucket.entries.orEmpty()) {
                if (entry.position != null && seen.add(entry.classId)) {
                    add(
                        UIPlacementClearTimelineOverride(
                            scope = clientScope,
                            leaf = UIPlacementTimelineLeaf.Position,
                            classId = entry.classId,
                        ),
                    )
                }
            }
        }
    }
}

@Composable
private fun inactiveChoiceSummary(item: InactiveTimelineChoice): String {
    val scopeLabel = timelineScopeLabel(item.scope)
    val (nameLabel, valueLabel) = when {
        item.classId != null && item.position != null ->
            timelineEditableClassLabel(item.classId) to timelineEditablePositionLabel(item.position)
        item.disclosure != null ->
            stringResource(R.string.settings_layout_timeline_leaf_disclosure) to timelineInactiveDisclosureLabel(item.disclosure)
        item.grouping != null ->
            stringResource(R.string.settings_layout_timeline_leaf_grouping) to timelineInactiveGroupingLabel(item.grouping)
        item.style != null ->
            stringResource(R.string.settings_layout_timeline_leaf_style) to timelineInactiveStyleLabel(item.style)
        else ->
            stringResource(R.string.settings_layout_timeline_class_other) to stringResource(R.string.settings_layout_timeline_option_other)
    }
    return stringResource(R.string.settings_layout_timeline_takeover_inactive_item, scopeLabel, nameLabel, valueLabel)
}

@Composable
private fun timelineScopeLabel(scope: UIPlacementScope): String {
    val res = when (scope.raw) {
        "global" -> R.string.settings_layout_timeline_scope_global
        "compact" -> R.string.settings_layout_timeline_scope_compact
        "regular" -> R.string.settings_layout_timeline_scope_regular
        "android:compact" -> R.string.settings_layout_timeline_scope_android_compact
        "android:regular" -> R.string.settings_layout_timeline_scope_android_regular
        "web:compact" -> R.string.settings_layout_timeline_scope_web_compact
        "web:regular" -> R.string.settings_layout_timeline_scope_web_regular
        "ios:compact" -> R.string.settings_layout_timeline_scope_ios_compact
        "ios:regular" -> R.string.settings_layout_timeline_scope_ios_regular
        "macos:regular", "macos:compact" -> R.string.settings_layout_timeline_scope_macos
        "harmony:compact" -> R.string.settings_layout_timeline_scope_harmony_compact
        "harmony:regular" -> R.string.settings_layout_timeline_scope_harmony_regular
        else -> R.string.settings_layout_timeline_scope_other
    }
    return stringResource(res)
}

@Composable
private fun timelineInactiveDisclosureLabel(value: UIPlacementTimelineDisclosure): String = when (value) {
    UIPlacementTimelineDisclosure.Collapsed -> stringResource(R.string.settings_layout_timeline_disclosure_collapsed)
    UIPlacementTimelineDisclosure.Expanded -> stringResource(R.string.settings_layout_timeline_disclosure_expanded)
    is UIPlacementTimelineDisclosure.Unknown -> stringResource(R.string.settings_layout_timeline_option_other)
}

@Composable
private fun timelineInactiveGroupingLabel(value: UIPlacementTimelineGrouping): String = when (value) {
    UIPlacementTimelineGrouping.Adjacent -> stringResource(R.string.settings_layout_timeline_grouping_adjacent)
    UIPlacementTimelineGrouping.SameClass -> stringResource(R.string.settings_layout_timeline_grouping_same_class)
    UIPlacementTimelineGrouping.Single -> stringResource(R.string.settings_layout_timeline_grouping_single)
    is UIPlacementTimelineGrouping.Unknown -> stringResource(R.string.settings_layout_timeline_option_other)
}

@Composable
private fun timelineInactiveStyleLabel(value: UIPlacementTimelineStyle): String = when (value) {
    UIPlacementTimelineStyle.Compact -> stringResource(R.string.settings_layout_timeline_style_compact)
    UIPlacementTimelineStyle.Card -> stringResource(R.string.settings_layout_timeline_style_card)
    is UIPlacementTimelineStyle.Unknown -> stringResource(R.string.settings_layout_timeline_option_other)
}

@Composable
private fun timelineEditablePositionLabel(position: UIPlacementTimelinePosition): String = when (position) {
    UIPlacementTimelinePosition.Inside -> stringResource(R.string.settings_layout_timeline_position_inside)
    UIPlacementTimelinePosition.Outside -> stringResource(R.string.settings_layout_timeline_position_outside)
    is UIPlacementTimelinePosition.Unknown -> stringResource(R.string.settings_layout_timeline_option_other)
}

@Composable
private fun timelineEditableClassLabel(classId: UIPlacementTimelineClassID): String {
    val res = when (classId) {
        UIPlacementTimelineClassID.Supervision -> R.string.settings_layout_timeline_class_supervision
        UIPlacementTimelineClassID.ConversationRelay -> R.string.settings_layout_timeline_class_conversation_relay
        UIPlacementTimelineClassID.PatrolFollowup -> R.string.settings_layout_timeline_class_patrol_followup
        UIPlacementTimelineClassID.ScheduledTask -> R.string.settings_layout_timeline_class_scheduled_task
        UIPlacementTimelineClassID.SettledDispatch -> R.string.settings_layout_timeline_class_settled_dispatch
        UIPlacementTimelineClassID.SettledApproval -> R.string.settings_layout_timeline_class_settled_approval
        UIPlacementTimelineClassID.InboxAutoForward -> R.string.settings_layout_timeline_class_inbox_auto_forward
        UIPlacementTimelineClassID.ExtensionInfo -> R.string.settings_layout_timeline_class_extension_info
        UIPlacementTimelineClassID.TaskDoneNotice -> R.string.settings_layout_timeline_class_task_done_notice
        UIPlacementTimelineClassID.AutoRollover -> R.string.settings_layout_timeline_class_auto_rollover
        UIPlacementTimelineClassID.TodayBriefing -> R.string.settings_layout_timeline_class_today_briefing
        UIPlacementTimelineClassID.ActiveTaskCard -> R.string.settings_layout_timeline_class_active_task_card
        UIPlacementTimelineClassID.AnsweredReceipt -> R.string.settings_layout_timeline_class_answered_receipt
        UIPlacementTimelineClassID.DraftSuggestion -> R.string.settings_layout_timeline_class_draft_suggestion
        UIPlacementTimelineClassID.DynamicViewReport -> R.string.settings_layout_timeline_class_dynamic_view_report
        UIPlacementTimelineClassID.CompactionRecap -> R.string.settings_layout_timeline_class_compaction_recap
        UIPlacementTimelineClassID.ModeChange -> R.string.settings_layout_timeline_class_mode_change
        UIPlacementTimelineClassID.DeviceHandoff -> R.string.settings_layout_timeline_class_device_handoff
        is UIPlacementTimelineClassID.Unknown -> R.string.settings_layout_timeline_class_other
    }
    return stringResource(res)
}
