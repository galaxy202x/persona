package persona.feature.agents

import androidx.compose.foundation.horizontalScroll
import androidx.compose.foundation.layout.Arrangement
import androidx.compose.foundation.layout.Column
import androidx.compose.foundation.layout.IntrinsicSize
import androidx.compose.foundation.layout.fillMaxWidth
import androidx.compose.foundation.layout.imePadding
import androidx.compose.foundation.layout.width
import androidx.compose.foundation.lazy.LazyColumn
import androidx.compose.foundation.lazy.items
import androidx.compose.foundation.rememberScrollState
import androidx.compose.material3.Text
import androidx.compose.runtime.Composable
import androidx.compose.runtime.LaunchedEffect
import androidx.compose.runtime.collectAsState
import androidx.compose.runtime.getValue
import androidx.compose.runtime.key
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.remember
import androidx.compose.runtime.rememberCoroutineScope
import androidx.compose.runtime.setValue
import androidx.compose.ui.Modifier
import androidx.compose.ui.platform.testTag
import androidx.compose.ui.res.pluralStringResource
import androidx.compose.ui.res.stringResource
import androidx.compose.ui.semantics.Role
import persona.core.contracts.api.ProjectGroupChange
import persona.core.contracts.generated.ProjectGroupID
import persona.core.contracts.generated.ProjectGroupsResult
import persona.core.contracts.generated.WorkspaceProjectGroup
import persona.core.designsystem.*

/** Only duplicate breadcrumbs need an ordinal. The underlying group IDs always identify the edits. */
internal fun groupLabels(groups: List<WorkspaceProjectGroup>, separator: String): Map<ProjectGroupID, String> {
    val counts = groups.groupingBy { it.path }.eachCount()
    val ordinals = mutableMapOf<String, Int>()
    return groups.associate { group ->
        val path = group.path
        val index = ordinals.getOrDefault(path, 0) + 1
        ordinals[path] = index
        group.id to if (counts[path] == 1) path else listOf(index.toString(), path).joinToString(separator)
    }
}

private enum class GroupField { Project, Destination, Parent, Group }

/** This form is reached only from the opted-in project context in an Orca worktree menu. */
@Composable
internal fun ProjectGroupSheet(owner: OrcaWorktreeActions, target: WorktreeTarget, onDismiss: () -> Unit) = key(owner, target.key) {
    val scope = rememberCoroutineScope()
    val editor = remember { ProjectGroupEditor(owner.api, target, scope, { owner.gate(target) }) { owner.changed() } }
    val state by editor.state.collectAsState()
    val access = owner.gate(target)
    LaunchedEffect(editor) { editor.refresh() }
    var field by remember { mutableStateOf<GroupField?>(null) }
    var deletion by remember(state.catalog?.revision) { mutableStateOf<ProjectGroupChange.ConfirmDelete?>(null) }
    val catalog = state.catalog
    val separator = stringResource(R.string.agents_new_recent_separator)
    val labels = remember(catalog, separator) { groupLabels(catalog?.groups.orEmpty(), separator) }
    val choosing = field
    if (choosing != null && catalog != null && access.writable && state.error == null) {
        GroupFieldSheet(choosing, catalog, labels, state.draft, { field = null }) {
            editor.update(it)
            field = null
        }
    } else JSheet(onDismiss = onDismiss, dismissible = !state.busy, title = stringResource(R.string.agents_groups_manage),
        scrollable = true) {
        Column(Modifier.fillMaxWidth().imePadding(), verticalArrangement = Arrangement.spacedBy(Tokens.Space.m)) {
            val machine = access.machine?.displayName ?: stringResource(R.string.agents_worktree_computer)
            Text(machine, style = PersonaTheme.type.callout, color = PersonaTheme.palette.detailInk)
            when {
                state.busy -> JInlineStatus(stringResource(if (catalog == null) R.string.agents_groups_reading else R.string.agents_groups_updating))
                access.reason != null -> JInlineStatus(stringResource(access.reason), tone = InlineTone.Caution, maxLines = Int.MAX_VALUE)
                state.error != null -> {
                    JInlineStatus(requireNotNull(state.error).text(), tone = InlineTone.Failed, maxLines = Int.MAX_VALUE)
                    if (catalog != null) Text(stringResource(R.string.agents_groups_reload), style = PersonaTheme.type.callout,
                        color = PersonaTheme.palette.ink)
                    val onRetry = editor::refresh
                    JButton(stringResource(R.string.agents_groups_refresh), onClick = onRetry, modifier = Modifier.fillMaxWidth())
                }
                catalog != null -> {
                    if (state.saved) JInlineStatus(stringResource(R.string.agents_groups_saved), tone = InlineTone.Done)
                    GroupForm(catalog, labels, state.draft, state.change, editor::update, { field = it }) {
                        val change = state.change
                        if (change is ProjectGroupChange.ConfirmDelete) deletion = change
                        else if (change != null) editor.confirm(change)
                    }
                }
            }
        }
    }
    val reviewed = deletion
    if (reviewed != null && reviewed == state.change && catalog != null && access.writable) {
        val group = catalog.groups.single { it.id == reviewed.groupId }
        JDialog(onDismiss = { deletion = null }, title = stringResource(R.string.agents_groups_delete_title, labels.getValue(group.id)),
            text = pluralStringResource(R.plurals.agents_groups_delete_explanation, group.projectCount, group.projectCount),
            destructive = true, confirm = stringResource(R.string.agents_dialog_delete) to {
                deletion = null
                editor.confirm(reviewed)
            })
    }
}

@Composable
private fun GroupForm(
    catalog: ProjectGroupsResult, labels: Map<ProjectGroupID, String>, draft: ProjectGroupDraft, change: ProjectGroupChange?,
    update: (ProjectGroupDraft) -> Unit, select: (GroupField) -> Unit, onConfirm: () -> Unit,
) {
    val modes = listOf(R.string.agents_groups_move, R.string.agents_groups_create,
        R.string.agents_groups_rename, R.string.agents_dialog_delete)
    val scroll = rememberScrollState()
    // The Board segments share the available width. Give them their intrinsic width inside the scrollable strip.
    JSegmented(modes.map { JSegment(stringResource(it)) }, draft.mode.ordinal,
        { update(draft.copy(mode = GroupEdit.entries[it])) }, Modifier.horizontalScroll(scroll).width(IntrinsicSize.Max),
        compact = true, revealIn = scroll)
    val selected = catalog.groups.singleOrNull { it.id == draft.groupId }
    when (draft.mode) {
        GroupEdit.Move -> {
            val project = catalog.projects.singleOrNull { it.id == draft.projectId }
            val current = catalog.groups.singleOrNull { it.id == project?.groupId }
            val none = stringResource(R.string.agents_groups_ungrouped)
            val destination = when (val target = draft.destination) {
                null -> null
                GroupDestination.Ungrouped -> none
                is GroupDestination.Named -> labels[target.id]
            }
            JRow(stringResource(R.string.agents_groups_project), subtitle = project?.let {
                listOf(it.name, it.path).joinToString(stringResource(R.string.agents_new_recent_separator))
            } ?: stringResource(R.string.agents_groups_choose_project), subtitleLines = Int.MAX_VALUE,
                enabled = catalog.projects.isNotEmpty(), onClick = { select(GroupField.Project) })
            if (project != null) Text(stringResource(R.string.agents_groups_current, current?.let { labels[it.id] } ?: none),
                style = PersonaTheme.type.caption, color = PersonaTheme.palette.detailInk)
            JRow(stringResource(R.string.agents_groups_destination),
                subtitle = destination ?: stringResource(R.string.agents_groups_choose), subtitleLines = Int.MAX_VALUE,
                enabled = project != null, onClick = { select(GroupField.Destination) })
        }
        GroupEdit.Create -> {
            val parent = catalog.groups.singleOrNull { it.id == draft.parentId }
            JRow(stringResource(R.string.agents_groups_parent), subtitle = parent?.let { labels[it.id] } ?: stringResource(
                if (draft.parentId == null) R.string.agents_groups_top_level else R.string.agents_groups_choose),
                subtitleLines = Int.MAX_VALUE, onClick = { select(GroupField.Parent) })
            JTextField(draft.createName, { update(draft.copy(createName = it)) }, Modifier.fillMaxWidth(),
                label = stringResource(R.string.agents_groups_name), singleLine = true)
        }
        GroupEdit.Rename, GroupEdit.Delete -> {
            JRow(stringResource(R.string.agents_groups_group), subtitle = selected?.let { labels[it.id] } ?: stringResource(R.string.agents_groups_choose),
                subtitleLines = Int.MAX_VALUE, enabled = catalog.groups.isNotEmpty(), onClick = { select(GroupField.Group) })
            if (draft.mode == GroupEdit.Rename) {
                JTextField(draft.renameName, { update(draft.copy(renameName = it)) }, Modifier.fillMaxWidth(),
                    label = stringResource(R.string.agents_groups_name), singleLine = true, enabled = selected != null)
            } else if (selected != null && !selected.canDelete) {
                JInlineStatus(stringResource(R.string.agents_groups_protected), tone = InlineTone.Caution, maxLines = Int.MAX_VALUE)
            }
        }
    }
    if (catalog.groups.isEmpty() && draft.mode != GroupEdit.Create)
        JInlineStatus(stringResource(R.string.agents_groups_empty), tone = InlineTone.Caution)
    val confirm = when (draft.mode) {
        GroupEdit.Move -> if (change is ProjectGroupChange.Ungroup) R.string.agents_groups_ungroup else R.string.agents_groups_move_project
        GroupEdit.Create -> R.string.agents_groups_create_group
        GroupEdit.Rename -> R.string.agents_dialog_save
        GroupEdit.Delete -> R.string.agents_groups_delete_group
    }
    JButton(stringResource(confirm), onClick = onConfirm, modifier = Modifier.fillMaxWidth().testTag("groups.confirm"),
        kind = if (draft.mode == GroupEdit.Delete) JButtonKind.Destructive else JButtonKind.Primary, enabled = change != null)
}

@Composable
private fun GroupFieldSheet(
    field: GroupField, catalog: ProjectGroupsResult, labels: Map<ProjectGroupID, String>, draft: ProjectGroupDraft,
    onDismiss: () -> Unit, update: (ProjectGroupDraft) -> Unit,
) {
    val project = field == GroupField.Project
    val title = stringResource(if (project) R.string.agents_groups_choose_project else R.string.agents_groups_choose)
    JSheet(onDismiss, title = title) {
        var query by remember { mutableStateOf("") }
        JSearchField(query, { query = it }, stringResource(R.string.agents_groups_search), Modifier.fillMaxWidth())
        val projects = remember(catalog, query) {
            catalog.projects.filter { it.name.contains(query.trim(), true) || it.path.contains(query.trim(), true) }
        }
        val groups = remember(catalog, query) { catalog.groups.filter { it.path.contains(query.trim(), true) } }
        key(query) {
            LazyColumn(Modifier.fillMaxWidth().weight(1f, fill = false).imePadding()) {
                if (project) {
                    items(projects, key = { it.id.raw }) { row ->
                        GroupChoice(row.name, row.path, row.id == draft.projectId) { update(draft.select(row)) }
                    }
                } else {
                    if (query.isBlank() && field == GroupField.Parent) item {
                        GroupChoice(stringResource(R.string.agents_groups_top_level), null, draft.parentId == null) {
                            update(draft.copy(parentId = null))
                        }
                    }
                    if (query.isBlank() && field == GroupField.Destination) item {
                        GroupChoice(stringResource(R.string.agents_groups_ungrouped), null, draft.destination == GroupDestination.Ungrouped) {
                            update(draft.copy(destination = GroupDestination.Ungrouped))
                        }
                    }
                    items(groups, key = { it.id.raw }) { group ->
                        val selected = when (field) {
                            GroupField.Parent -> draft.parentId == group.id
                            GroupField.Destination -> draft.destination == GroupDestination.Named(group.id)
                            else -> draft.groupId == group.id
                        }
                        GroupChoice(labels.getValue(group.id), null, selected) {
                            update(when (field) {
                                GroupField.Parent -> draft.copy(parentId = group.id)
                                GroupField.Destination -> draft.copy(destination = GroupDestination.Named(group.id))
                                else -> draft.select(group)
                            })
                        }
                    }
                }
                if (query.isNotBlank() && (if (project) projects.isEmpty() else groups.isEmpty())) item {
                    Text(stringResource(R.string.agents_groups_no_match), style = PersonaTheme.type.callout, color = PersonaTheme.palette.detailInk)
                }
            }
        }
    }
}

@Composable
private fun GroupChoice(name: String, path: String?, selected: Boolean, choose: () -> Unit) {
    JRow(name, subtitle = path, leading = { JRadio(selected, null) }, selected = selected, role = Role.RadioButton,
        titleLines = Int.MAX_VALUE, subtitleLines = Int.MAX_VALUE, chevron = false, onClick = choose)
}
