package persona.feature.settings

import android.content.Context
import androidx.compose.foundation.layout.Box
import androidx.compose.foundation.layout.Column
import androidx.compose.foundation.layout.Row
import androidx.compose.foundation.layout.fillMaxSize
import androidx.compose.foundation.layout.fillMaxWidth
import androidx.compose.foundation.layout.height
import androidx.compose.foundation.layout.heightIn
import androidx.compose.foundation.layout.Spacer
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
import androidx.compose.runtime.setValue
import androidx.compose.runtime.staticCompositionLocalOf
import androidx.compose.runtime.saveable.rememberSaveable
import androidx.compose.ui.Alignment
import androidx.compose.ui.Modifier
import androidx.compose.ui.platform.LocalContext
import androidx.compose.ui.platform.LocalDensity
import androidx.compose.ui.platform.testTag
import androidx.compose.ui.res.stringResource
import androidx.compose.ui.semantics.LiveRegionMode
import androidx.compose.ui.semantics.Role
import androidx.compose.ui.semantics.liveRegion
import androidx.compose.ui.semantics.semantics
import androidx.compose.ui.semantics.stateDescription
import androidx.lifecycle.compose.collectAsStateWithLifecycle
import kotlinx.coroutines.launch
import persona.core.contracts.CompactFocusPresetId
import persona.core.contracts.UIPlacementAccess
import persona.core.contracts.UIPlacementApplyPlanEdit
import persona.core.contracts.UIPlacementBatchEdit
import persona.core.contracts.UIPlacementEdit
import persona.core.contracts.UIPlacementEditResult
import persona.core.contracts.UIPlacementEditor
import persona.core.contracts.UIPlacementEditorState
import persona.core.contracts.UIPlacementGroupedUndoEdit
import persona.core.contracts.api.SidebarNavigationStore
import persona.core.contracts.generated.UIPlacementID
import persona.core.contracts.generated.UIPlacementIndent
import persona.core.contracts.generated.UIPlacementIndentAnchor
import persona.core.contracts.generated.UIPlacementLeaf
import persona.core.contracts.generated.UIPlacementOwnerRef
import persona.core.contracts.generated.UIPlacementPlan
import persona.core.contracts.generated.UIPlacementPlanChange
import persona.core.contracts.generated.UIPlacementPlanChangeState
import persona.core.contracts.generated.UIPlacementPlanSource
import persona.core.contracts.generated.UIPlacementPlanSourceKind
import persona.core.contracts.generated.UIPlacementPlanValue
import persona.core.contracts.generated.UIPlacementRegionID
import persona.core.contracts.generated.UIPlacementScope
import persona.core.contracts.generated.UIPlacementTimelineClassID
import persona.core.contracts.generated.UIPlacementTimelinePlanChange
import persona.core.contracts.generated.UIPlacementTimelinePosition
import persona.core.contracts.generated.UIPlacementVisibility
import persona.core.designsystem.GroupPosition
import persona.core.designsystem.JAction
import persona.core.designsystem.JActionSheet
import persona.core.designsystem.JCheckbox
import persona.core.designsystem.JDialog
import persona.core.designsystem.JGroupItem
import persona.core.designsystem.JIcon
import persona.core.designsystem.JIconButton
import persona.core.designsystem.JListPage
import persona.core.designsystem.JNotice
import persona.core.designsystem.JRow
import persona.core.designsystem.JSectionHeader
import persona.core.designsystem.JToastHost
import persona.core.designsystem.LocalWindowLayout
import persona.core.designsystem.PersonaTheme
import persona.core.designsystem.Status
import persona.core.designsystem.Tokens
import persona.core.designsystem.icons.PersonaIcons
import persona.core.designsystem.rememberToastState
import persona.core.moduleapi.SecondaryAction
import persona.core.moduleapi.SecondaryPlacement
import persona.core.moduleapi.SecondaryPlacementRegion
import persona.core.moduleapi.secondaryPlacementSnapshot
import persona.core.moduleapi.UIPlacementFormFactor
import persona.core.moduleapi.UIPlacementVisibilityTarget
import persona.core.moduleapi.moveBefore
import persona.core.moduleapi.restoreRegion
import persona.core.moduleapi.visibilityTarget

/** The app supplies projections from the conversation controls it actually renders. */
interface ConversationPlacements {
    @Composable fun header(state: UIPlacementEditorState, form: UIPlacementFormFactor): PlacementSection
    @Composable fun composer(state: UIPlacementEditorState, form: UIPlacementFormFactor): PlacementSection
    @Composable fun messages(state: UIPlacementEditorState, form: UIPlacementFormFactor): PlacementSection
    /** Message process-block controls, e.g. the two-state background-activity fold switch (#36137). */
    @Composable fun processBlocks(state: UIPlacementEditorState, form: UIPlacementFormFactor): PlacementSection? = null
    @Composable fun hasPrompts(): Boolean
    @Composable fun prompts(form: UIPlacementFormFactor): PromptSection?
}

val LocalConversationPlacements = staticCompositionLocalOf<ConversationPlacements?> { null }

data class PlacementSection(
    val rows: List<PlacementRow>,
    val restore: UIPlacementEdit?,
    val moveBefore: ((UIPlacementID, UIPlacementID, List<UIPlacementID>) -> UIPlacementEdit?)? = null,
)

data class PromptSection(val editor: UIPlacementEditor, val state: UIPlacementEditorState, val options: PlacementSection)

@Composable
internal fun SettingsServices.hasInterfaceLayout() =
    uiPlacements != null || sidebarNavigation != null || LocalConversationPlacements.current?.hasPrompts() == true

@Composable
internal fun InterfaceLayoutSettingsPage(
    editor: UIPlacementEditor?,
    assistantName: String,
    sidebar: SidebarNavigationStore?,
    pages: List<SidebarOrganizerPage>,
    onBack: () -> Unit,
    onSidebar: () -> Unit,
) {
    val toast = rememberToastState()
    val visibility = sidebar?.let { store ->
        LaunchedEffect(store) { store.refresh() }
        val state by key(store) { store.state.collectAsStateWithLifecycle() }
        rememberSidebarVisibility(store, state, pages, toast)
    }
    val hasPrompts = LocalConversationPlacements.current?.hasPrompts() == true
    Box(Modifier.fillMaxSize()) {
        JListPage(title = stringResource(R.string.settings_layout_title), onBack = onBack) {
            if (editor != null || hasPrompts) {
                item("chat") { LayoutSectionHeading(R.string.settings_layout_chat) }
                if (editor != null) {
                    item("overall-recommendation-update") { OverallRecommendationUpdateItem(editor) }
                    item("protected-undo-placement") { ProtectedUndoPlacementItem(editor) }
                    item("compact-focus-preset") { CompactFocusPresetItem(editor) }
                    item("composer-tools-placement") { ComposerPlacementSettings(editor) }
                    item("conversation-header-placement") { ConversationHeaderPlacementSettings(editor, collapsible = true) }
                    item("message-footer-placement") { MessagePlacementSettings(editor) }
                    item("message-process-block-placement") { MessageProcessBlockPlacementSettings(editor) }
                    item("timeline-placement") { TimelinePlacementSettings(editor) }
                }
                if (hasPrompts) item("saved-prompt-placement") { SavedPromptPlacementSettings(assistantName, collapsible = true) }
            }
            if (visibility != null) {
                item("sidebar") {
                    JSectionHeader(stringResource(R.string.settings_layout_sidebar))
                    if (visibility.editable) {
                        Text(stringResource(R.string.settings_sidebar_pages_synced_footer),
                            style = PersonaTheme.type.callout, color = PersonaTheme.palette.ink2)
                        Spacer(Modifier.height(Tokens.Space.s))
                    }
                    JGroupItem(GroupPosition.Single) {
                        JRow(stringResource(R.string.settings_sidebar_pages_title), titleLines = 2,
                            subtitle = stringResource(R.string.settings_sidebar_pages_detail), subtitleLines = Int.MAX_VALUE,
                            leadingIcon = PersonaIcons.sidebar, onClick = onSidebar)
                    }
                }
                hiddenSidebarEntries(visibility)
            }
            if (editor != null) {
                item("other") { LayoutSectionHeading(R.string.settings_layout_other) }
                secondaryPlacementGroups.forEach { group ->
                    item(key = group.title) { SecondaryPagePlacementSettings(editor, group) }
                }
            }
        }
        JToastHost(toast, Modifier.align(Alignment.TopCenter))
    }
}

@Composable
private fun LayoutSectionHeading(title: Int) {
    JSectionHeader(stringResource(title))
    Text(windowScope(placementForm()), style = PersonaTheme.type.callout, color = PersonaTheme.palette.ink2)
    Spacer(Modifier.height(Tokens.Space.s))
}

@Composable
private fun placementForm() =
    if (LocalWindowLayout.current.regular) UIPlacementFormFactor.Regular else UIPlacementFormFactor.Compact

@Composable
private fun windowScope(form: UIPlacementFormFactor) = stringResource(
    if (form == UIPlacementFormFactor.Regular) R.string.settings_layout_regular else R.string.settings_layout_compact,
)

@Composable
fun ProtectedUndoPlacementItem(editor: UIPlacementEditor) {
    val state = key(editor) { editor.state.collectAsStateWithLifecycle().value }
    val scope = rememberCoroutineScope()
    var saving by remember(editor) { mutableStateOf(false) }
    var note by remember(editor) { mutableStateOf<Int?>(null) }
    val snapshot = state.snapshot
    val undo = snapshot?.protectedUndo
    if (undo == null && note == null) return
    Column {
        if (undo != null) {
            val undoTitle = if (undo.presetId?.raw == CompactFocusPresetId.raw) {
                R.string.settings_layout_undo_preset_compact_focus
            } else {
                R.string.settings_layout_undo_last_change
            }
            JGroupItem(GroupPosition.Single) {
                JRow(
                    stringResource(undoTitle),
                    titleLines = 2,
                    leadingIcon = PersonaIcons.undo,
                    enabled = state.access == UIPlacementAccess.Ready && !saving,
                    value = if (saving || state.access == UIPlacementAccess.Saving) {
                        stringResource(R.string.settings_layout_saving)
                    } else null,
                    onClick = {
                        val current = editor.state.value.snapshot
                        val marker = current?.protectedUndo
                        if (current == null || marker == null || saving) return@JRow
                        saving = true
                        note = null
                        scope.launch {
                            try {
                                val outcome = editor.edit(current, UIPlacementGroupedUndoEdit(marker.revision))
                                note = when (outcome) {
                                    UIPlacementEditResult.Saved -> null
                                    UIPlacementEditResult.Conflict -> R.string.settings_layout_conflict
                                    UIPlacementEditResult.TooLarge -> R.string.settings_layout_recommendation_update_too_many
                                    UIPlacementEditResult.Unavailable -> R.string.settings_layout_unavailable
                                    UIPlacementEditResult.Failed -> R.string.settings_layout_failed
                                }
                            } finally {
                                saving = false
                            }
                        }
                    },
                )
            }
        }
        note?.let { noteRes ->
            Spacer(Modifier.height(Tokens.Space.s))
            Text(stringResource(noteRes),
                Modifier.semantics { liveRegion = LiveRegionMode.Polite },
                style = PersonaTheme.type.callout, color = PersonaTheme.palette.ink2)
        }
    }
}

/**
 * Discovers an overall recommendation update computed by the server (`ui_placements_plan_v1`). The row stays hidden
 * when the Hub does not advertise plan support, is read-only or unsupported, returns an empty diff, or for a digest
 * the user ignored. Safe `new` and `update` changes are preselected while `overrides` and `dormant` changes remain
 * unchecked until chosen; confirmation submits one batch-exclusive `apply_plan` carrying the selected opaque keys.
 */
@Composable
internal fun OverallRecommendationUpdateItem(editor: UIPlacementEditor) {
    val state = key(editor) { editor.state.collectAsStateWithLifecycle().value }
    val form = placementForm()
    val snapshot = state.snapshot
    val context = LocalContext.current
    val dismissals = remember(context) { OverallRecommendationDismissals(context) }
    val owner = snapshot?.layout?.owner
    val digest = snapshot?.recommendation?.digest.orEmpty()
    var ignored by remember(owner, form, digest) {
        mutableStateOf(
            if (owner != null && digest.isNotBlank()) dismissals.isIgnored(owner, form.clientScope, digest) else false,
        )
    }
    val scope = rememberCoroutineScope()
    var saving by remember(editor) { mutableStateOf(false) }
    var confirmOpen by remember(editor) { mutableStateOf(false) }
    var note by remember(editor) { mutableStateOf<Int?>(null) }
    var reloadNonce by remember(editor, form) { mutableStateOf(0) }
    val canPlan = snapshot != null && snapshot.planSupported &&
        state.access != UIPlacementAccess.ReadOnly &&
        state.access != UIPlacementAccess.Unsupported &&
        !ignored
    var fetchedPlan by remember(editor, form) { mutableStateOf<UIPlacementPlan?>(null) }
    LaunchedEffect(editor, owner, snapshot?.layout?.revision, digest, form, canPlan, reloadNonce) {
        fetchedPlan = if (canPlan) {
            editor.fetchPlan(
                form.clientScope,
                UIPlacementPlanSource(kind = UIPlacementPlanSourceKind.Recommendation),
            )
        } else {
            null
        }
    }
    val rawPlan = fetchedPlan?.takeIf {
        snapshot != null && it.revision == snapshot.layout.revision && it.scope == form.clientScope
    }
    val nativeEntryLabels = if (canPlan && rawPlan != null) conversationEntryLabels(state, form) else emptyMap()
    val plan = remember(rawPlan, nativeEntryLabels.keys) {
        rawPlan?.let { filterRecognizedPlacementPlan(it, nativeEntryLabels.keys) }
    }
    LaunchedEffect(form, plan?.revision, plan?.planDigest) {
        confirmOpen = false
    }
    val changes = plan?.changes.orEmpty()
    val timelineChanges = plan?.timelineChanges.orEmpty()
    val totalCount = changes.size + timelineChanges.size
    var selectedKeys by remember(plan?.planDigest, plan?.revision, changes, timelineChanges) {
        mutableStateOf(
            buildSet {
                changes.filter { it.state.isDefaultSelected() }.forEach { add(it.key) }
                timelineChanges.filter { it.state.isDefaultSelected() }.forEach { add(it.key) }
            },
        )
    }

    if (!canPlan || plan == null || totalCount == 0) return

    val ready = state.access == UIPlacementAccess.Ready && !saving
    val orderedSelectedKeys = buildList {
        changes.forEach { if (it.key in selectedKeys) add(it.key) }
        timelineChanges.forEach { if (it.key in selectedKeys) add(it.key) }
    }.distinct()
    Column {
        JGroupItem(GroupPosition.Single) {
            JRow(
                stringResource(R.string.settings_layout_recommendation_update_title),
                titleLines = 2,
                subtitle = stringResource(
                    R.string.settings_layout_recommendation_update_summary, totalCount,
                ),
                subtitleLines = Int.MAX_VALUE,
                leadingIcon = PersonaIcons.ai,
                enabled = ready,
                value = if (saving || state.access == UIPlacementAccess.Saving) {
                    stringResource(R.string.settings_layout_saving)
                } else null,
                onClick = {
                    note = null
                    confirmOpen = true
                },
                trailing = {
                    JIconButton(
                        PersonaIcons.close,
                        stringResource(R.string.settings_layout_recommendation_update_ignore),
                        onClick = {
                            if (owner != null) {
                                dismissals.dismiss(owner, form.clientScope, digest)
                                ignored = true
                            }
                        },
                        enabled = !saving,
                        raised = false,
                        modifier = Modifier.testTag("ignore-overall-recommendation"),
                    )
                },
            )
        }
        note?.let { noteRes ->
            Spacer(Modifier.height(Tokens.Space.s))
            Text(
                stringResource(noteRes),
                Modifier.semantics { liveRegion = LiveRegionMode.Polite },
                style = PersonaTheme.type.callout,
                color = PersonaTheme.palette.ink2,
            )
        }
    }

    if (confirmOpen) {
        JDialog(
            onDismiss = { if (!saving) confirmOpen = false },
            title = stringResource(R.string.settings_layout_recommendation_update_dialog_title),
            text = stringResource(R.string.settings_layout_recommendation_update_dialog_body),
            content = {
                Column(
                    Modifier.fillMaxWidth().heightIn(max = Tokens.Size.box280)
                        .verticalScroll(rememberScrollState()),
                ) {
                    changes.groupBy { it.regionId }.forEach { (regionId, regionChanges) ->
                        Text(
                            overallRegionTitle(regionId),
                            style = PersonaTheme.type.callout,
                            color = PersonaTheme.palette.ink,
                        )
                        Spacer(Modifier.height(Tokens.Space.s))
                        regionChanges.forEachIndexed { index, change ->
                            key(change.key) {
                                JGroupItem(GroupPosition.of(index, regionChanges.size)) {
                                    val checked = change.key in selectedKeys
                                    JRow(
                                        planChangeTitle(change, nativeEntryLabels),
                                        modifier = Modifier.testTag("overall-change-row-${change.key}"),
                                        subtitle = planChangeSubtitle(change, nativeEntryLabels),
                                        titleLines = 2,
                                        subtitleLines = Int.MAX_VALUE,
                                        chevron = false,
                                        role = Role.Checkbox,
                                        enabled = !saving,
                                        onClick = {
                                            if (!saving) {
                                                selectedKeys = if (checked) {
                                                    selectedKeys - change.key
                                                } else {
                                                    selectedKeys + change.key
                                                }
                                            }
                                        },
                                        trailing = {
                                            JCheckbox(
                                                checked,
                                                null,
                                                enabled = !saving,
                                                modifier = Modifier.testTag("overall-change-${change.key}"),
                                            )
                                        },
                                    )
                                }
                            }
                        }
                        Spacer(Modifier.height(Tokens.Space.m))
                    }
                    if (timelineChanges.isNotEmpty()) {
                        Text(
                            stringResource(R.string.settings_layout_timeline_title),
                            style = PersonaTheme.type.callout,
                            color = PersonaTheme.palette.ink,
                        )
                        Spacer(Modifier.height(Tokens.Space.s))
                        timelineChanges.forEachIndexed { index, change ->
                            key(change.key) {
                                JGroupItem(GroupPosition.of(index, timelineChanges.size)) {
                                    val checked = change.key in selectedKeys
                                    JRow(
                                        timelineClassLabel(change.classId).orEmpty(),
                                        modifier = Modifier.testTag("overall-change-row-${change.key}"),
                                        subtitle = timelinePlanChangeSubtitle(change),
                                        titleLines = 2,
                                        subtitleLines = Int.MAX_VALUE,
                                        chevron = false,
                                        role = Role.Checkbox,
                                        enabled = !saving,
                                        onClick = {
                                            if (!saving) {
                                                selectedKeys = if (checked) {
                                                    selectedKeys - change.key
                                                } else {
                                                    selectedKeys + change.key
                                                }
                                            }
                                        },
                                        trailing = {
                                            JCheckbox(
                                                checked,
                                                null,
                                                enabled = !saving,
                                                modifier = Modifier.testTag("overall-change-${change.key}"),
                                            )
                                        },
                                    )
                                }
                            }
                        }
                        Spacer(Modifier.height(Tokens.Space.m))
                    }
                    if (orderedSelectedKeys.isEmpty()) {
                        Text(
                            stringResource(R.string.settings_layout_recommendation_update_none),
                            style = PersonaTheme.type.callout,
                            color = PersonaTheme.palette.ink2,
                        )
                    }
                }
            },
            confirm = stringResource(R.string.settings_layout_recommendation_update_apply) to {
                val preview = editor.state.value.snapshot
                if (preview != null && !saving && orderedSelectedKeys.isNotEmpty()) {
                    confirmOpen = false
                    saving = true
                    note = null
                    scope.launch {
                        try {
                            val outcome = editor.edit(preview, UIPlacementApplyPlanEdit(plan, orderedSelectedKeys))
                            if (outcome == UIPlacementEditResult.Conflict) reloadNonce++
                            note = when (outcome) {
                                UIPlacementEditResult.Saved -> null
                                UIPlacementEditResult.Conflict -> R.string.settings_layout_conflict
                                UIPlacementEditResult.TooLarge -> R.string.settings_layout_recommendation_update_too_many
                                UIPlacementEditResult.Unavailable -> R.string.settings_layout_unavailable
                                UIPlacementEditResult.Failed -> R.string.settings_layout_failed
                            }
                        } finally {
                            saving = false
                        }
                    }
                }
            },
            confirmEnabled = orderedSelectedKeys.isNotEmpty() && !saving,
            confirmLoading = saving,
        )
    }
}

private fun UIPlacementPlanChangeState.isDefaultSelected(): Boolean =
    this == UIPlacementPlanChangeState.New || this == UIPlacementPlanChangeState.Update

/** SharedPreferences-backed suppression for exactly one owner, client scope and recommendation digest. */
internal class OverallRecommendationDismissals(context: Context) {
    private val preferences = context.applicationContext
        .getSharedPreferences("layout-recommendation-updates", Context.MODE_PRIVATE)

    fun isIgnored(owner: UIPlacementOwnerRef, scope: UIPlacementScope, digest: String): Boolean =
        preferences.getBoolean(dismissKey(owner, scope, digest), false)

    fun dismiss(owner: UIPlacementOwnerRef, scope: UIPlacementScope, digest: String) {
        preferences.edit().putBoolean(dismissKey(owner, scope, digest), true).apply()
    }
}

internal fun dismissKey(
    owner: UIPlacementOwnerRef,
    scope: UIPlacementScope,
    digest: String,
): String = buildString {
    for (part in listOf(owner.kind.raw, owner.hubScope, owner.managerId.raw, scope.raw, digest)) {
        append(part.length).append(':').append(part)
    }
}

private val secondaryActionsById: Map<UIPlacementID, SecondaryAction> by lazy {
    SecondaryAction.entries.associateBy { it.id }
}

private val secondaryRegionLabelsById: Map<UIPlacementRegionID, Int> by lazy {
    buildMap {
        secondaryPlacementGroups.forEach { group ->
            group.sections.forEach { (region, labelRes) ->
                put(region.region.id, labelRes)
            }
        }
    }
}

private fun knownRegionLabelRes(regionId: UIPlacementRegionID): Int? = when (regionId.raw) {
    "core/conversation.header" -> R.string.settings_layout_conversation_header
    "core/composer.actions" -> R.string.settings_layout_composer_tools
    "core/message.footer" -> R.string.settings_layout_message_actions
    "core/message.process-blocks" -> R.string.settings_layout_message_process_blocks
    "core/composer.saved-prompts" -> R.string.settings_layout_prompt_title
    else -> secondaryRegionLabelsById[regionId]
}

private fun isRecognizedPlacementEntry(
    entryId: UIPlacementID,
    knownEntryIds: Set<UIPlacementID>,
): Boolean =
    entryId in knownEntryIds ||
        entryId in secondaryActionsById ||
        knownOverallEntryLabel(entryId) != null ||
        (entryId.raw.startsWith(SavedPromptEntryPrefix) && entryId.raw.length > SavedPromptEntryPrefix.length)

/**
 * Filters a server diff plan down to regions, controls, order entries, and timeline classes recognized by this
 * Android build. Shared by both recommendation updates and presets; preserves `owner`, `revision`, `scope`, `source`,
 * and `planDigest` verbatim so `apply_plan` submits against the exact server plan identity.
 */
internal fun filterRecognizedPlacementPlan(
    plan: UIPlacementPlan,
    knownEntryIds: Set<UIPlacementID> = emptySet(),
): UIPlacementPlan = plan.copy(
    changes = plan.changes.mapNotNull { change -> filterRecognizedPlanChange(change, knownEntryIds) },
    timelineChanges = plan.timelineChanges?.filter { change -> knownTimelineClassLabelRes(change.classId) != null },
)

private fun filterRecognizedPlanChange(
    change: UIPlacementPlanChange,
    knownEntryIds: Set<UIPlacementID>,
): UIPlacementPlanChange? {
    if (knownRegionLabelRes(change.regionId) == null) return null
    val entryId = change.id
    if (entryId != null && !isRecognizedPlacementEntry(entryId, knownEntryIds)) return null
    if (change.leaf == UIPlacementLeaf.Order) {
        val filteredCurrentOrder = change.current?.order?.filter { isRecognizedPlacementEntry(it, knownEntryIds) }
        val filteredTargetOrder = change.target.order?.filter { isRecognizedPlacementEntry(it, knownEntryIds) }
        if (filteredTargetOrder.isNullOrEmpty()) return null
        if (filteredCurrentOrder != null && filteredCurrentOrder == filteredTargetOrder) return null
        return change.copy(
            current = change.current?.copy(order = filteredCurrentOrder?.takeIf { it.isNotEmpty() }),
            target = change.target.copy(order = filteredTargetOrder),
        )
    }
    return change
}

@Composable
private fun overallRegionTitle(regionId: UIPlacementRegionID): String =
    knownRegionLabelRes(regionId)?.let { stringResource(it) }.orEmpty()

/**
 * Labels from the sections the app actually renders. This keeps dynamic saved-prompt names and native action names
 * identical to the main placement editor; [knownOverallEntryLabel] covers previews and test hosts that do not provide
 * the conversation surfaces.
 */
@Composable
private fun conversationEntryLabels(
    state: UIPlacementEditorState,
    form: UIPlacementFormFactor,
): Map<UIPlacementID, String> {
    val placements = LocalConversationPlacements.current ?: return emptyMap()
    val sections = mutableListOf<PlacementSection?>()
    sections += placements.header(state, form)
    sections += placements.messages(state, form)
    sections += placements.composer(state, form)
    sections += placements.processBlocks(state, form)
    if (placements.hasPrompts()) sections += placements.prompts(form)?.options
    return sections.filterNotNull().flatMap { it.rows }.associate { it.id to it.title }
}

@Composable
private fun resolveEntryLabel(
    entryId: UIPlacementID,
    nativeEntryLabels: Map<UIPlacementID, String>,
): String? {
    val secondary = secondaryActionsById[entryId]
    val knownLabel = knownOverallEntryLabel(entryId)
    return when {
        nativeEntryLabels[entryId] != null -> nativeEntryLabels.getValue(entryId)
        secondary != null -> stringResource(secondary.layoutLabel)
        knownLabel != null -> stringResource(knownLabel)
        entryId.raw.startsWith(SavedPromptEntryPrefix) && entryId.raw.length > SavedPromptEntryPrefix.length ->
            stringResource(R.string.settings_layout_entry_saved_prompt)
        else -> null
    }
}

@Composable
private fun planChangeTitle(
    change: UIPlacementPlanChange,
    nativeEntryLabels: Map<UIPlacementID, String>,
): String {
    val leaf = stringResource(
        when (change.leaf) {
            UIPlacementLeaf.Binding -> R.string.settings_layout_recommendation_leaf_binding
            UIPlacementLeaf.Visibility -> R.string.settings_layout_recommendation_leaf_visibility
            UIPlacementLeaf.Order -> R.string.settings_layout_recommendation_leaf_order
            UIPlacementLeaf.Limit -> R.string.settings_layout_recommendation_leaf_limit
            UIPlacementLeaf.Variant -> R.string.settings_layout_recommendation_leaf_variant
            UIPlacementLeaf.Slot -> R.string.settings_layout_recommendation_leaf_slot
            UIPlacementLeaf.EntryVariant -> R.string.settings_layout_recommendation_leaf_entry_variant
            UIPlacementLeaf.Indent -> R.string.settings_layout_recommendation_leaf_indent
            else -> R.string.settings_layout_recommendation_item
        },
    )
    val entryId = change.id ?: return leaf
    val entryName = resolveEntryLabel(entryId, nativeEntryLabels) ?: return leaf
    return stringResource(R.string.settings_layout_recommendation_change_title, entryName, leaf)
}

/** Native conversation actions cannot be referenced from this feature module, so keep their settings labels here. */
private fun knownOverallEntryLabel(entryId: UIPlacementID): Int? = when (entryId.raw) {
    "core/conversation.session-overview" -> R.string.settings_layout_entry_session_overview
    "core/conversation.files" -> R.string.settings_layout_entry_files
    "core/conversation.new-chat" -> R.string.settings_layout_entry_new_chat
    "core/conversation.share" -> R.string.settings_layout_entry_share_conversation
    "core/conversation.find" -> R.string.settings_layout_entry_search
    "core/conversation.knowledge" -> R.string.settings_layout_entry_knowledge
    "core/conversation.rename" -> R.string.settings_layout_entry_rename
    "core/conversation.topics" -> R.string.settings_layout_entry_conversation_review
    "core/conversation.terminal" -> R.string.settings_layout_entry_terminal
    "core/message.copy" -> R.string.settings_layout_entry_copy
    "core/message.translate" -> R.string.settings_layout_entry_translate
    "core/message.select-text" -> R.string.settings_layout_entry_select
    "core/message.quote" -> R.string.settings_layout_entry_quote
    "core/message.forward" -> R.string.settings_layout_entry_forward
    "core/message.share-image" -> R.string.settings_layout_entry_share
    "core/message.star" -> R.string.settings_layout_entry_star
    "core/message.react" -> persona.core.designsystem.R.string.designsystem_reaction_react
    "core/message.use-as-context" -> R.string.settings_layout_entry_use_as_context
    "core/message.edit" -> R.string.settings_layout_entry_edit
    "core/message.fork" -> R.string.settings_layout_entry_fork
    "core/message.rewind-conversation" -> R.string.settings_layout_entry_rewind
    "core/message.rewind-code" -> R.string.settings_layout_entry_rewind_code
    "core/message.delete" -> R.string.settings_layout_entry_delete
    "core/message.turn-usage" -> R.string.settings_layout_entry_request_details
    "core/message.background-activity" -> R.string.settings_layout_background_activity
    "core/composer.open-attachments" -> R.string.settings_layout_entry_add_attachments
    "core/composer.attach-local" -> R.string.settings_layout_entry_attach_local
    "core/composer.reference-file" -> R.string.settings_layout_entry_reference_file
    "core/composer.reference-session" -> R.string.settings_layout_entry_reference_session
    "core/composer.expand" -> persona.core.designsystem.R.string.designsystem_composer_expand
    "core/composer.model" -> R.string.settings_layout_entry_model
    "module/voice/dictation" -> R.string.settings_layout_entry_dictate
    else -> null
}

private const val BackgroundActivityEntryId = "core/message.background-activity"
private const val SavedPromptEntryPrefix = "saved-prompt/fill_draft/"

@Composable
private fun planChangeSubtitle(
    change: UIPlacementPlanChange,
    nativeEntryLabels: Map<UIPlacementID, String>,
): String {
    val current = planValueLabel(change, change.current, nativeEntryLabels) ?: "—"
    val target = planValueLabel(change, change.target, nativeEntryLabels)
    val values = if (target != null) "$current → $target" else current
    return appendPlanStateNote(values, change.state)
}

@Composable
private fun timelinePlanChangeSubtitle(change: UIPlacementTimelinePlanChange): String {
    val current = change.current?.let { timelinePositionLabel(it) } ?: "—"
    val target = timelinePositionLabel(change.target)
    return appendPlanStateNote("$current → $target", change.state)
}

@Composable
private fun appendPlanStateNote(values: String, state: UIPlacementPlanChangeState): String = when (state) {
    UIPlacementPlanChangeState.Overrides ->
        "$values\n${stringResource(R.string.settings_layout_recommendation_update_override)}"
    UIPlacementPlanChangeState.Dormant ->
        "$values\n${stringResource(R.string.settings_layout_recommendation_update_dormant)}"
    else -> values
}

@Composable
private fun timelinePositionLabel(position: UIPlacementTimelinePosition): String = when (position) {
    UIPlacementTimelinePosition.Inside -> stringResource(R.string.settings_layout_timeline_position_inside)
    UIPlacementTimelinePosition.Outside -> stringResource(R.string.settings_layout_timeline_position_outside)
    is UIPlacementTimelinePosition.Unknown -> position.raw
}

private fun knownTimelineClassLabelRes(classId: UIPlacementTimelineClassID): Int? = when (classId) {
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
    is UIPlacementTimelineClassID.Unknown -> null
}

@Composable
private fun timelineClassLabel(classId: UIPlacementTimelineClassID): String? =
    knownTimelineClassLabelRes(classId)?.let { stringResource(it) }

@Composable
private fun planValueLabel(
    change: UIPlacementPlanChange,
    value: UIPlacementPlanValue?,
    nativeEntryLabels: Map<UIPlacementID, String>,
): String? {
    if (value == null) return null
    return when (change.leaf) {
        UIPlacementLeaf.Visibility -> value.visibility?.let { planVisibilityLabel(change.id, it) }
        UIPlacementLeaf.Slot -> value.slot?.let { planSlotLabel(it.raw) }
        UIPlacementLeaf.EntryVariant -> value.entryVariant?.let { planVariantLabel(change.id, it.raw) }
        UIPlacementLeaf.Variant -> value.variant?.let { planVariantLabel(change.id, it.raw) }
        UIPlacementLeaf.Limit -> value.limit?.toString()
        UIPlacementLeaf.Indent -> value.indent?.let { planIndentLabel(it) }
        UIPlacementLeaf.Order -> value.order?.takeIf { it.isNotEmpty() }
            ?.mapNotNull { resolveEntryLabel(it, nativeEntryLabels) }
            ?.takeIf { it.isNotEmpty() }
            ?.joinToString(" · ")
        UIPlacementLeaf.Binding -> buildList {
            value.visibility?.let { add(planVisibilityLabel(change.id, it)) }
            value.slot?.let { add(planSlotLabel(it.raw)) }
            value.entryVariant?.let { add(planVariantLabel(change.id, it.raw)) }
        }.takeIf { it.isNotEmpty() }?.joinToString(" · ")
        is UIPlacementLeaf.Unknown -> buildList {
            value.visibility?.let { add(planVisibilityLabel(change.id, it)) }
            value.slot?.let { add(planSlotLabel(it.raw)) }
            value.entryVariant?.let { add(planVariantLabel(change.id, it.raw)) }
            value.variant?.let { add(planVariantLabel(change.id, it.raw)) }
            value.limit?.let { add(it.toString()) }
            value.indent?.let { add(planIndentLabel(it)) }
        }.takeIf { it.isNotEmpty() }?.joinToString(" · ")
    }
}

@Composable
private fun planVisibilityLabel(entryId: UIPlacementID?, visibility: UIPlacementVisibility): String {
    if (entryId?.raw == BackgroundActivityEntryId) {
        return when (visibility) {
            UIPlacementVisibility.Pinned -> stringResource(R.string.settings_layout_background_expanded)
            UIPlacementVisibility.Hidden -> stringResource(R.string.settings_layout_background_collapsed)
            UIPlacementVisibility.More -> stringResource(R.string.settings_layout_more)
            is UIPlacementVisibility.Unknown -> visibility.raw
        }
    }
    return when (visibility) {
        UIPlacementVisibility.Pinned -> stringResource(R.string.settings_layout_pinned)
        UIPlacementVisibility.More -> stringResource(R.string.settings_layout_more)
        UIPlacementVisibility.Hidden -> stringResource(R.string.settings_layout_hidden)
        is UIPlacementVisibility.Unknown -> visibility.raw
    }
}

@Composable
private fun planSlotLabel(raw: String): String = when (raw) {
    "in-composer" -> stringResource(R.string.settings_layout_recommendation_value_slot_composer)
    "bottom-bar" -> stringResource(R.string.settings_layout_recommendation_value_slot_bottom_bar)
    else -> raw
}

@Composable
private fun planVariantLabel(entryId: UIPlacementID?, raw: String): String = when (raw) {
    "full" -> if (entryId?.raw == "core/composer.model") {
        stringResource(R.string.settings_layout_model_full)
    } else {
        stringResource(R.string.settings_layout_recommendation_value_full)
    }
    "compact" -> stringResource(R.string.settings_layout_model_compact)
    "icon-label" -> stringResource(R.string.settings_layout_recommendation_value_icon_label)
    "icon" -> stringResource(R.string.settings_layout_recommendation_value_icon)
    "label" -> stringResource(R.string.settings_layout_recommendation_value_label)
    "summary" -> stringResource(R.string.settings_layout_recommendation_value_summary)
    "percent" -> stringResource(R.string.settings_layout_recommendation_value_percent)
    "bar" -> stringResource(R.string.settings_layout_recommendation_value_bar)
    "ring" -> stringResource(R.string.settings_layout_recommendation_value_ring)
    "workspace-branch" -> stringResource(R.string.settings_layout_recommendation_value_workspace_branch)
    "branch" -> stringResource(R.string.settings_layout_recommendation_value_branch)
    "default" -> stringResource(R.string.settings_layout_recommendation_value_default)
    "comfortable" -> stringResource(R.string.settings_layout_recommendation_value_comfortable)
    "labeled" -> stringResource(R.string.settings_layout_recommendation_value_labeled)
    else -> raw
}

@Composable
private fun planIndentLabel(indent: UIPlacementIndent): String {
    val heading = indent.headingUnits
    val row = indent.rowUnits
    val anchor = when (indent.anchor) {
        UIPlacementIndentAnchor.Disclosure -> stringResource(R.string.settings_layout_recommendation_value_indent_disclosure)
        UIPlacementIndentAnchor.Dot -> stringResource(R.string.settings_layout_recommendation_value_indent_dot)
        else -> null
    }
    return if (heading != null && row != null && anchor != null) {
        stringResource(R.string.settings_layout_recommendation_value_indent, heading, row, anchor)
    } else {
        listOfNotNull(heading?.toString(), row?.toString(), indent.anchor?.raw).joinToString(":")
    }
}

/**
 * The curated Compact Focus preset entry powered by the server diff plan (`ui_placements_plan_v1`). It stays hidden
 * when the Hub does not advertise plan support, does not offer this preset, or is read-only/unsupported. Applying
 * sends one batch-exclusive `apply_plan` with all returned opaque keys; a 409 conflict rereads once and reloads the
 * server plan so the user can confirm again.
 */
@Composable
fun CompactFocusPresetItem(editor: UIPlacementEditor) {
    val state = key(editor) { editor.state.collectAsStateWithLifecycle().value }
    val form = placementForm()
    val snapshot = state.snapshot
    val presetAdvertised = snapshot?.recommendation?.presets?.let { presets ->
        presets.any { it.id == CompactFocusPresetId }
    } ?: true
    val canPlan = snapshot != null && snapshot.planSupported && presetAdvertised &&
        state.access != UIPlacementAccess.ReadOnly &&
        state.access != UIPlacementAccess.Unsupported
    var reloadNonce by remember(editor, form) { mutableStateOf(0) }
    var fetchedPlan by remember(editor, form) { mutableStateOf<UIPlacementPlan?>(null) }
    LaunchedEffect(editor, snapshot?.layout?.owner, snapshot?.layout?.revision, snapshot?.recommendation?.digest, form, canPlan, reloadNonce) {
        fetchedPlan = if (canPlan) {
            editor.fetchPlan(
                form.clientScope,
                UIPlacementPlanSource(
                    kind = UIPlacementPlanSourceKind.Preset,
                    presetId = CompactFocusPresetId,
                ),
            )
        } else {
            null
        }
    }
    val rawPlan = fetchedPlan?.takeIf {
        snapshot != null && it.revision == snapshot.layout.revision && it.scope == form.clientScope
    }
    val nativeEntryLabels = if (canPlan && rawPlan != null) conversationEntryLabels(state, form) else emptyMap()
    val plan = remember(rawPlan, nativeEntryLabels.keys) {
        rawPlan?.let { filterRecognizedPlacementPlan(it, nativeEntryLabels.keys) }
    }
    if (!canPlan || plan == null) return

    val activeChanges = plan.changes.filter { it.state != UIPlacementPlanChangeState.Dormant }
    val activeTimelineChanges = plan.timelineChanges.orEmpty().filter { it.state != UIPlacementPlanChangeState.Dormant }
    val selectedKeys = buildList {
        activeChanges.forEach { add(it.key) }
        activeTimelineChanges.forEach { add(it.key) }
    }.distinct()
    val isEmpty = selectedKeys.isEmpty()
    val hasGlobalChange = activeChanges.any { it.writeScope.raw == "global" } ||
        activeTimelineChanges.isNotEmpty()
    val scope = rememberCoroutineScope()
    var saving by remember(editor) { mutableStateOf(false) }
    var confirmOpen by remember(editor, form, plan.revision, plan.planDigest) { mutableStateOf(false) }
    var note by remember(editor) { mutableStateOf<Int?>(null) }
    val ready = state.access == UIPlacementAccess.Ready && !saving
    Column {
        JGroupItem(GroupPosition.Single) {
            JRow(
                stringResource(R.string.settings_layout_preset_compact_focus),
                titleLines = 2,
                subtitle = stringResource(R.string.settings_layout_preset_compact_focus_hint),
                leadingIcon = PersonaIcons.ai,
                enabled = ready,
                value = when {
                    saving || state.access == UIPlacementAccess.Saving ->
                        stringResource(R.string.settings_layout_saving)
                    isEmpty -> stringResource(R.string.settings_layout_preset_compact_focus_applied)
                    else -> null
                },
                onClick = {
                    note = null
                    if (!isEmpty) confirmOpen = true
                },
            )
        }
        note?.let { noteRes ->
            Spacer(Modifier.height(Tokens.Space.s))
            Text(stringResource(noteRes),
                Modifier.semantics { liveRegion = LiveRegionMode.Polite },
                style = PersonaTheme.type.callout, color = PersonaTheme.palette.ink2)
        }
    }
    if (confirmOpen) {
        JDialog(
            onDismiss = { if (!saving) confirmOpen = false },
            title = stringResource(R.string.settings_layout_preset_compact_focus_confirm_title),
            text = stringResource(R.string.settings_layout_preset_compact_focus_confirm_body),
            content = {
                if (hasGlobalChange) {
                    Text(
                        stringResource(R.string.settings_layout_preset_compact_focus_confirm_global),
                        style = PersonaTheme.type.callout,
                        color = PersonaTheme.palette.ink2,
                    )
                }
            },
            confirm = stringResource(R.string.settings_layout_preset_compact_focus_apply) to {
                val preview = editor.state.value.snapshot
                if (preview != null && !isEmpty && !saving) {
                    confirmOpen = false
                    saving = true
                    note = null
                    scope.launch {
                        try {
                            val outcome = editor.edit(preview, UIPlacementApplyPlanEdit(plan, selectedKeys))
                            if (outcome == UIPlacementEditResult.Conflict) reloadNonce++
                            note = when (outcome) {
                                UIPlacementEditResult.Saved -> null
                                UIPlacementEditResult.Conflict -> R.string.settings_layout_conflict
                                UIPlacementEditResult.TooLarge -> R.string.settings_layout_recommendation_update_too_many
                                UIPlacementEditResult.Unavailable -> R.string.settings_layout_unavailable
                                UIPlacementEditResult.Failed -> R.string.settings_layout_failed
                            }
                        } finally {
                            saving = false
                        }
                    }
                }
            },
            confirmLoading = saving,
        )
    }
}

@Composable
fun ConversationHeaderPlacementSettings(editor: UIPlacementEditor, collapsible: Boolean = false) {
    val state = key(editor) { editor.state.collectAsStateWithLifecycle().value }
    val form = placementForm()
    val section = LocalConversationPlacements.current?.header(state, form)
    key(form) {
        val overflow = stringResource(R.string.settings_layout_overflow)
        val scopeHint = if (collapsible) overflow else "${windowScope(form)}\n$overflow"
        PlacementSettingsSection(
            editor, state, stringResource(R.string.settings_layout_conversation_header), scopeHint, section?.rows.orEmpty(),
            collapsible = collapsible, restore = section?.restore,
        )
    }
}

@Composable
fun SavedPromptPlacementSettings(assistantName: String, collapsible: Boolean = false) {
    val form = placementForm()
    val section = LocalConversationPlacements.current?.prompts(form) ?: return
    val ownerHint = stringResource(R.string.settings_layout_prompt_hint, assistantName)
    key(section.editor, form, section.state.assistant) {
        PlacementSettingsSection(section.editor, section.state,
            stringResource(R.string.settings_layout_prompt_title), if (collapsible) ownerHint else "$ownerHint\n${windowScope(form)}", section.options.rows,
            privatePrompts = true, collapsible = collapsible, restore = section.options.restore)
    }
}

@Composable
fun MessagePlacementSettings(editor: UIPlacementEditor, collapsible: Boolean = true) {
    ChatToolPlacementSettings(editor, stringResource(R.string.settings_layout_message_actions), collapsible) { state, form ->
        LocalConversationPlacements.current?.messages(state, form)
    }
}

/**
 * Message process-block controls (#36137): the background-activity fold is a two-state switch (Collapsed / Expanded),
 * not the three-state Pin/More/Hide menu the action surfaces use. The app supplies the native row and its labels.
 */
@Composable
fun MessageProcessBlockPlacementSettings(editor: UIPlacementEditor, collapsible: Boolean = true) {
    val state = key(editor) { editor.state.collectAsStateWithLifecycle().value }
    val form = placementForm()
    val section = LocalConversationPlacements.current?.processBlocks(state, form) ?: return
    key(form) {
        PlacementSettingsSection(
            editor, state, stringResource(R.string.settings_layout_message_process_blocks),
            stringResource(R.string.settings_layout_background_activity_hint), section.rows,
            collapsible = collapsible, restore = section.restore,
        )
    }
}

@Composable
fun ComposerPlacementSettings(editor: UIPlacementEditor, collapsible: Boolean = true) {
    ChatToolPlacementSettings(editor, stringResource(R.string.settings_layout_composer_tools), collapsible) { state, form ->
        LocalConversationPlacements.current?.composer(state, form)
    }
}

@Composable
private fun ChatToolPlacementSettings(
    editor: UIPlacementEditor, title: String, collapsible: Boolean,
    options: @Composable (UIPlacementEditorState, UIPlacementFormFactor) -> PlacementSection?,
) {
    val state = key(editor) { editor.state.collectAsStateWithLifecycle().value }
    val form = placementForm()
    val section = options(state, form)
    key(form) {
        PlacementSettingsSection(
            editor, state, title, if (collapsible) null else windowScope(form), section?.rows.orEmpty(),
            pinLabel = R.string.settings_layout_toolbar, collapsible = collapsible, restore = section?.restore,
            moveBefore = section?.moveBefore,
        )
    }
}

@Composable
fun SecondaryPagePlacementSettings(editor: UIPlacementEditor, group: SecondaryPlacementGroup) {
    val state = key(editor) { editor.state.collectAsStateWithLifecycle().value }
    val form = placementForm()
    val sections = group.sections
    val preview = state.secondaryPlacementSnapshot()
    val title = stringResource(group.title)
    if (sections.size > 1 && !PlacementDisclosure(title)) return
    if (sections.size > 1 && preview != null) {
        val resets = sections.flatMap { (surface, _) ->
            preview.restoreRegion(surface.region, form)?.patch(preview)?.operations.orEmpty()
        }
        if (resets.isNotEmpty()) key(form) {
            // The placement endpoint accepts at most 64 operations per revision.
            PlacementSettingsSection(editor, state, title, scopeHint = null, rows = emptyList(),
                groupReset = resets.chunked(64).map(::UIPlacementBatchEdit))
        }
    }
    for ((surface, label) in sections) key(form, surface) {
        val layout = remember(preview, form, surface) { SecondaryPlacement(preview, form, surface) }
        val region = surface.region
        val rows = layout.order(surface.actions).map { action ->
            PlacementRow(action.id, stringResource(action.layoutLabel), layout.choice(action),
                preview?.visibilityTarget(region, form, action.id))
        }
        PlacementSettingsSection(
            editor, state, stringResource(label), null, rows,
            pinLabel = R.string.settings_layout_show,
            moreLabel = R.string.settings_layout_move_to_more,
            collapsible = true,
            restore = preview?.restoreRegion(region, form),
            moveBefore = { id, before, order -> preview?.moveBefore(region, form, id, before, order) },
            sharedMenu = surface in ContextMenuRegions,
        )
    }
}

private val ContextMenuRegions = setOf(
    SecondaryPlacementRegion.AgentRow, SecondaryPlacementRegion.AgentWorktree,
    SecondaryPlacementRegion.FilePreview, SecondaryPlacementRegion.FileBrowser, SecondaryPlacementRegion.LinkPreview,
)

data class PlacementRow(
    val id: UIPlacementID,
    val title: String,
    val choice: UIPlacementVisibility,
    val target: UIPlacementVisibilityTarget? = null,
    val modelDisplay: (@Composable (Boolean, (UIPlacementEdit?) -> Unit) -> Unit)? = null,
    /** The visibility choices the editor sheet offers; null offers the full three-state set. */
    val choices: List<UIPlacementVisibility>? = null,
    /** Per-choice display labels for rows whose vocabulary is not Pin/More/Hide (e.g. Collapsed/Expanded). */
    val choiceLabels: Map<UIPlacementVisibility, String>? = null,
)

internal data class PlacementMoves(val up: (() -> Unit)?, val down: (() -> Unit)?)

@Composable
private fun PlacementSettingsSection(
    editor: UIPlacementEditor,
    state: UIPlacementEditorState,
    title: String,
    scopeHint: String?,
    rows: List<PlacementRow>,
    privatePrompts: Boolean = false,
    pinLabel: Int = R.string.settings_layout_pinned,
    moreLabel: Int = R.string.settings_layout_more,
    collapsible: Boolean = false,
    restore: UIPlacementEdit? = null,
    groupReset: List<UIPlacementEdit> = emptyList(),
    moveBefore: ((UIPlacementID, UIPlacementID, List<UIPlacementID>) -> UIPlacementEdit?)? = null,
    sharedMenu: Boolean = false,
) {
    if (collapsible && !PlacementDisclosure(title)) return
    val scope = rememberCoroutineScope()
    var editing by remember(editor) { mutableStateOf<UIPlacementID?>(null) }
    var saving by remember(editor) { mutableStateOf(false) }
    var result by remember(editor) { mutableStateOf<UIPlacementEditResult?>(null) }
    val preview = state.snapshot
    val ready = state.access == UIPlacementAccess.Ready && !saving
    val pinned = stringResource(if (privatePrompts) R.string.settings_layout_prompt_pinned else pinLabel)
    val more = stringResource(if (privatePrompts) R.string.settings_layout_prompt_more else moreLabel)
    val hidden = stringResource(R.string.settings_layout_hidden)
    val labels = mapOf(UIPlacementVisibility.Pinned to pinned, UIPlacementVisibility.More to more, UIPlacementVisibility.Hidden to hidden)
    val picked = rows.firstOrNull { it.id == editing }
    val target = picked?.target

    fun save(changes: List<UIPlacementEdit>) {
        if (!ready || saving || preview == null || changes.isEmpty()) return
        saving = true
        result = null
        scope.launch {
            try {
                var current = preview
                for (change in changes) {
                    val base = current ?: break
                    result = editor.edit(base, change)
                    if (result != UIPlacementEditResult.Saved) break
                    current = editor.state.value.snapshot?.takeIf { it.layout.owner == base.layout.owner }
                }
            } finally {
                saving = false
            }
        }
    }
    fun save(change: UIPlacementEdit?) = save(listOfNotNull(change))

    // Bots has a place of its own on top of the Agents list: there is no order to move it in.
    val movable = rows.filter { it.target != null && it.choice != UIPlacementVisibility.Hidden }.filterNot { it.id == SecondaryAction.DirectoryBots.id }
    fun moves(row: PlacementRow): PlacementMoves? {
        if (moveBefore == null || row !in movable) return null
        val peers = if (sharedMenu) movable else movable.filter { it.choice == row.choice }
        if (peers.size < 2) return null
        val order = peers.map { it.id }
        val index = order.indexOf(row.id)
        return PlacementMoves(
            up = order.getOrNull(index - 1)?.let { before -> { save(moveBefore(row.id, before, order)) } },
            down = order.getOrNull(index + 1)?.let { after -> { save(moveBefore(after, row.id, order)) } },
        )
    }

    Column {
        if (!collapsible && groupReset.isEmpty()) JSectionHeader(title)
        if (scopeHint != null) Text(scopeHint, style = PersonaTheme.type.callout, color = PersonaTheme.palette.ink2)
        val fallbackStatus = when {
            rows.isEmpty() && privatePrompts -> R.string.settings_layout_prompt_empty
            rows.isNotEmpty() && rows.all { it.target == null } -> R.string.settings_layout_unsupported
            else -> null
        }
        PlacementStatusFeedback(
            saving = saving,
            state = state,
            result = result,
            fallbackStatus = fallbackStatus,
            onRetry = editor::refresh,
        )
        val sectionItems = rows.map { row ->
            val value = row.choiceLabels?.get(row.choice) ?: labels.getValue(row.choice)
            val actions = moves(row)
            PlacementSectionItem(
                id = row.id,
                title = row.title,
                value = value,
                enabled = ready && row.target != null,
                onClick = { editing = row.id },
                forceSubtitle = actions != null,
                trailing = actions?.let { { PlacementMoveButtons(row.title, it, ready) } },
                extraContent = row.modelDisplay?.let { display -> { display(ready, ::save) } },
            )
        }
        val resetLabel = if (restore != null || groupReset.isNotEmpty()) {
            if (groupReset.isEmpty()) stringResource(R.string.settings_layout_restore_section)
            else stringResource(R.string.settings_layout_restore_page, title)
        } else null
        PlacementOptionGroup(
            items = sectionItems,
            ready = ready,
            resetLabel = resetLabel,
            onReset = if (resetLabel != null) {
                { if (groupReset.isEmpty()) save(restore) else save(groupReset) }
            } else null,
        )
    }
    if (picked != null && target != null && ready) {
        val actions = moves(picked)
        val choices = picked.choices ?: if (picked.id in inlineOnlyPlacements) {
            listOf(UIPlacementVisibility.Pinned, UIPlacementVisibility.Hidden)
        } else UIPlacementVisibility.ALL
        val choiceLabels = picked.choiceLabels ?: labels
        PlacementChoiceSheet(
            title = picked.title,
            options = choices.map { choice ->
                PlacementChoiceOption(
                    label = choiceLabels[choice] ?: labels.getValue(choice),
                    checked = picked.choice == choice,
                    enabled = picked.choice != choice || !target.hasOverride,
                    onSelect = { save(target.change(choice)) },
                )
            },
            onDismiss = { editing = null },
            moves = actions,
            restoreEnabled = target.hasOverride,
            onRestore = { save(target.change(null)) },
        )
    }
}

internal data class PlacementSectionItem(
    val id: Any,
    val title: String,
    val value: String,
    val enabled: Boolean,
    val onClick: () -> Unit,
    val forceSubtitle: Boolean = false,
    val trailing: (@Composable () -> Unit)? = null,
    val extraContent: (@Composable () -> Unit)? = null,
)

internal data class PlacementChoiceOption(
    val label: String,
    val checked: Boolean,
    val enabled: Boolean,
    val onSelect: () -> Unit,
)

internal fun placementAccessStatusMessage(access: UIPlacementAccess): Int? = when (access) {
    UIPlacementAccess.Saving -> R.string.settings_layout_saving
    UIPlacementAccess.Loading -> R.string.settings_layout_loading
    UIPlacementAccess.Unsupported -> R.string.settings_layout_unsupported
    UIPlacementAccess.ReadOnly -> R.string.settings_layout_read_only
    UIPlacementAccess.Unavailable -> R.string.settings_layout_unavailable
    UIPlacementAccess.Ready -> null
}

@Composable
internal fun PlacementStatusFeedback(
    saving: Boolean,
    state: UIPlacementEditorState,
    result: UIPlacementEditResult?,
    fallbackStatus: Int? = null,
    onRetry: () -> Unit,
) {
    val status = when {
        saving -> R.string.settings_layout_saving
        else -> placementAccessStatusMessage(state.access) ?: when (result) {
            UIPlacementEditResult.Conflict -> R.string.settings_layout_conflict
            UIPlacementEditResult.TooLarge -> R.string.settings_layout_recommendation_update_too_many
            UIPlacementEditResult.Failed -> R.string.settings_layout_failed
            else -> fallbackStatus
        }
    }
    if (status != null) {
        Spacer(Modifier.height(Tokens.Space.s))
        val feedback = Modifier.semantics { liveRegion = LiveRegionMode.Polite }
        if (status == R.string.settings_layout_unavailable) {
            JNotice(
                stringResource(status),
                feedback,
                status = Status.Offline,
                actionLabel = stringResource(R.string.settings_retry_read),
                onAction = onRetry,
            )
        } else {
            Text(stringResource(status), feedback, style = PersonaTheme.type.callout, color = PersonaTheme.palette.ink2)
        }
    }
}

@Composable
internal fun PlacementOptionGroup(
    items: List<PlacementSectionItem>,
    ready: Boolean,
    resetLabel: String? = null,
    onReset: (() -> Unit)? = null,
) {
    val hasReset = resetLabel != null && onReset != null
    val groupSize = items.size + if (hasReset) 1 else 0
    if (items.isNotEmpty()) Spacer(Modifier.height(Tokens.Space.s))
    val stacked = LocalDensity.current.fontScale >= 1.3f
    items.forEachIndexed { index, item ->
        key(item.id) {
            JGroupItem(GroupPosition.of(index, groupSize)) {
                val useSubtitle = stacked || item.forceSubtitle
                JRow(
                    item.title,
                    value = item.value.takeUnless { useSubtitle },
                    subtitle = item.value.takeIf { useSubtitle },
                    titleLines = Int.MAX_VALUE,
                    enabled = item.enabled,
                    onClick = item.onClick,
                    trailing = item.trailing,
                )
                item.extraContent?.invoke()
            }
        }
    }
    if (hasReset) {
        JGroupItem(GroupPosition.of(items.size, groupSize)) {
            JRow(
                resetLabel!!,
                titleLines = 2,
                enabled = ready,
                chevron = false,
                onClick = onReset!!,
            )
        }
    }
}

@Composable
internal fun PlacementChoiceSheet(
    title: String,
    options: List<PlacementChoiceOption>,
    onDismiss: () -> Unit,
    moves: PlacementMoves? = null,
    restoreEnabled: Boolean? = null,
    onRestore: (() -> Unit)? = null,
) {
    JActionSheet(
        title = title,
        onDismiss = onDismiss,
        multilineActions = true,
        actions = buildList {
            options.forEach { option ->
                add(JAction(option.label, checked = option.checked, enabled = option.enabled, onClick = option.onSelect))
            }
            moves?.up?.let {
                add(JAction(stringResource(R.string.settings_layout_move_up), separatorBefore = true, onClick = it))
            }
            moves?.down?.let {
                add(JAction(stringResource(R.string.settings_layout_move_down), separatorBefore = moves.up == null, onClick = it))
            }
            if (restoreEnabled != null && onRestore != null) {
                add(
                    JAction(
                        stringResource(R.string.settings_layout_restore),
                        enabled = restoreEnabled,
                        separatorBefore = true,
                        onClick = onRestore,
                    ),
                )
            }
        },
    )
}

@Composable
private fun PlacementMoveButtons(title: String, moves: PlacementMoves, ready: Boolean) {
    Row {
        JIconButton(PersonaIcons.queueUp, stringResource(R.string.settings_sidebar_pages_move_up, title),
            onClick = { moves.up?.invoke() }, enabled = ready && moves.up != null, raised = false)
        JIconButton(PersonaIcons.down, stringResource(R.string.settings_sidebar_pages_move_down, title),
            onClick = { moves.down?.invoke() }, enabled = ready && moves.down != null, raised = false)
    }
}

@Composable
internal fun PlacementDisclosure(title: String): Boolean {
    var open by rememberSaveable { mutableStateOf(false) }
    val description = stringResource(if (open) R.string.settings_src_quota_expanded else R.string.settings_src_quota_collapsed)
    JGroupItem(GroupPosition.Single) {
        JRow(title, Modifier.semantics { stateDescription = description }, titleLines = 2,
            onClick = { open = !open }, trailing = {
                JIcon(if (open) PersonaIcons.expand else PersonaIcons.disclosure, null, size = Tokens.Size.markS,
                    tint = PersonaTheme.palette.ink3, decorative = true)
            })
    }
    if (open) Spacer(Modifier.height(Tokens.Space.s))
    return open
}
