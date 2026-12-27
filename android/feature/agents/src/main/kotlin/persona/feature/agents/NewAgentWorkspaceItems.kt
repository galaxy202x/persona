package persona.feature.agents

import androidx.compose.foundation.layout.Arrangement
import androidx.compose.foundation.layout.Column
import androidx.compose.foundation.layout.Row
import androidx.compose.foundation.layout.fillMaxWidth
import androidx.compose.foundation.layout.imePadding
import androidx.compose.foundation.layout.padding
import androidx.compose.foundation.lazy.LazyColumn
import androidx.compose.foundation.lazy.LazyListScope
import androidx.compose.foundation.lazy.itemsIndexed
import androidx.compose.material3.Text
import androidx.compose.runtime.Composable
import androidx.compose.runtime.LaunchedEffect
import androidx.compose.runtime.getValue
import androidx.compose.runtime.key
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.remember
import androidx.compose.runtime.saveable.rememberSaveable
import androidx.compose.runtime.setValue
import androidx.compose.ui.Alignment
import androidx.compose.ui.Modifier
import androidx.compose.ui.platform.LocalDensity
import androidx.compose.ui.platform.testTag
import androidx.compose.ui.res.stringResource
import androidx.compose.ui.semantics.Role
import androidx.compose.ui.semantics.selected
import androidx.compose.ui.semantics.semantics
import androidx.compose.ui.text.style.TextOverflow
import persona.core.contracts.api.AgentWorkspace
import persona.core.designsystem.*
import persona.core.designsystem.icons.PersonaIcons

// Keep short lists directly tappable. A large catalog should not push the rest of the form down by dozens of screens.
private const val InlineWorkspaceLimit = 4

internal fun LazyListScope.newAgentWorkspaceItems(
    state: NewAgentState, editable: Boolean, onPick: (AgentWorkspace) -> Unit, onRetry: () -> Unit, onOpen: () -> Unit,
) {
    val sections = state.workspaces
    if (sections.isEmpty() && state.workspaceRead == WorkspaceRead.Idle) return
    // The selected directory already shows the only workspace and how to switch back to a folder.
    if (state.workspace != null && sections.singleOrNull()?.rows?.singleOrNull()?.workspace == state.workspace) return
    val large = sections.size > InlineWorkspaceLimit || sections.sumOf { it.rows.size } > InlineWorkspaceLimit
    item("workspaces-title") {
        JSectionHeader(stringResource(R.string.agents_workspace_title))
        when (state.workspaceRead) {
            WorkspaceRead.Idle -> Unit
            WorkspaceRead.Loading -> JLinearProgress(null)
            WorkspaceRead.Failed -> if (state.workspace == null) {
                WorkspaceReadNotice(
                    stringResource(if (sections.isEmpty()) R.string.agents_workspace_failed else R.string.agents_workspace_partial),
                    onRetry = onRetry, enabled = editable,
                )
            }
        }
    }
    val enabled = editable && state.workspaceRead != WorkspaceRead.Loading
    if (large) item("workspace-picker") {
        WorkspacePickerRow(sections, state.workspace, enabled, onOpen)
    } else workspaceRows(sections, state.workspace, enabled, onPick)
}

/** Retry just the read that failed without navigating or resetting the draft. */
@Composable
internal fun WorkspaceReadNotice(
    text: String, onRetry: () -> Unit, enabled: Boolean, modifier: Modifier = Modifier, tone: InlineTone = InlineTone.Caution,
) {
    JInlineStatus(text, modifier, tone = tone, maxLines = Int.MAX_VALUE, action = {
        JTextButton(stringResource(R.string.agents_model_retry), onClick = onRetry, enabled = enabled)
    })
}

@Composable
private fun WorkspacePickerRow(
    sections: List<NewAgentWorkspaceSection>, picked: AgentWorkspace?, enabled: Boolean, onOpen: () -> Unit,
) {
    val engines = remember(sections) {
        sections.asSequence().flatMap { it.rows.asSequence() }.map { it.workspace.source }.distinct()
            .mapNotNull(HostingEngine::fromId).toList()
    }
    val title = stringResource(R.string.agents_workspace_choose)
    JGroupItem(GroupPosition.Single) {
        JRow(
            if (picked == null) title else stringResource(R.string.agents_workspace_change),
            modifier = Modifier.testTag("newAgent.workspaces"),
            subtitle = engines.joinToString(stringResource(persona.core.designsystem.R.string.designsystem_separator)) { it.displayName },
            leading = {
                val single = engines.singleOrNull()
                if (single is HostingEngine.Known) JHostingEngineMark(single.known, Tokens.Size.iconS)
                else JIcon(PersonaIcons.gitBranch, null, tint = PersonaTheme.palette.ink2, decorative = true)
            },
            enabled = enabled,
            onClick = onOpen,
        )
    }
}

/** The form owns this sheet so moving or recreating a lazy row cannot lose focus or the current query. */
@Composable
internal fun NewAgentWorkspaceSheet(
    state: NewAgentState, onPick: (AgentWorkspace) -> Unit, onDismiss: () -> Unit,
) {
    val sections = state.workspaces
    if (state.locked || state.browsing || sections.isEmpty()) {
        LaunchedEffect(Unit) { onDismiss() }
        return
    }
    JSheet(onDismiss = onDismiss, title = stringResource(R.string.agents_workspace_choose)) {
        var query by rememberSaveable(state.machineId) { mutableStateOf("") }
        val shown = remember(sections, query) { NewAgentWorkspaces.search(sections, query) }
        JSearchField(query, { query = it }, stringResource(R.string.agents_workspace_search),
            modifier = Modifier.fillMaxWidth().testTag("newAgent.workspaceSearch"))
        // Only the results restart at the top. The search field keeps focus and the sheet keeps its height.
        key(query) {
            LazyColumn(Modifier.fillMaxWidth().weight(1f).imePadding().testTag("newAgent.workspaceResults")) {
                if (shown.isEmpty()) item {
                    Text(stringResource(R.string.agents_workspace_no_match), Modifier.padding(vertical = Tokens.Space.l),
                        style = PersonaTheme.type.callout, color = PersonaTheme.palette.detailInk)
                }
                workspaceRows(shown, state.workspace, enabled = true) { workspace ->
                    onDismiss()
                    onPick(workspace)
                }
            }
        }
    }
}

private fun LazyListScope.workspaceRows(
    sections: List<NewAgentWorkspaceSection>, picked: AgentWorkspace?, enabled: Boolean, onPick: (AgentWorkspace) -> Unit,
) {
    for ((position, section) in sections.withIndex()) {
        val group = section.project?.group
        if (group != sections.getOrNull(position - 1)?.project?.group && section.heading != null) {
            item("workspace-projects:${section.key}") {
                JSectionHeader(group?.name ?: stringResource(R.string.agents_other_projects))
            }
        }
        val only = section.rows.singleOrNull()
        if (group == null || only?.kind != NewAgentWorkspaceKind.Folder || section.heading != only.title) item("workspaces-group:${section.key}") {
            JSectionHeader(section.heading ?: stringResource(R.string.agents_workspace_other), sub = true)
        }
        itemsIndexed(section.rows, key = { _, row -> "workspace:${row.workspace.source}:${row.workspace.sourceId}" }) { index, row ->
            val workspace = row.workspace
            val selected = picked?.source == workspace.source && picked.sourceId == workspace.sourceId
            JGroupItem(GroupPosition.of(index, section.rows.size)) {
                JRow(modifier = Modifier.semantics { this.selected = selected }, role = Role.RadioButton,
                    selected = selected, enabled = enabled, onClick = { onPick(workspace) }, chevron = false) {
                    JRadio(selected, null, enabled = enabled)
                    WorkspaceDetails(row, Modifier.weight(1f).padding(start = Tokens.Space.m))
                }
            }
        }
    }
}

/** Always leave a line for the path. Project and branch names can be longer than the width of the phone. */
@Composable
internal fun WorkspaceDetails(row: NewAgentWorkspaceRow, modifier: Modifier, showFullPath: Boolean = false) {
    val palette = PersonaTheme.palette
    val type = PersonaTheme.type
    val large = LocalDensity.current.fontScale >= 1.3f
    Column(modifier, verticalArrangement = Arrangement.spacedBy(Tokens.Space.xxs)) {
        Row(verticalAlignment = Alignment.CenterVertically, horizontalArrangement = Arrangement.spacedBy(Tokens.Space.s)) {
            Text(row.title, Modifier.weight(1f, fill = false), style = type.label, color = palette.ink,
                maxLines = when { showFullPath -> Int.MAX_VALUE; large -> 3; else -> 2 }, overflow = TextOverflow.Ellipsis)
            if ((row.workspace.pinOrder ?: 0) > 0) JIcon(PersonaIcons.pinned,
                stringResource(persona.core.designsystem.R.string.designsystem_project_pinned),
                size = Tokens.Size.markS, tint = palette.detailInk)
        }
        Text(workspaceLine(row), style = type.caption, color = palette.detailInk,
            maxLines = if (showFullPath) Int.MAX_VALUE else 2, overflow = TextOverflow.Ellipsis)
        Text(row.workspace.cwd, style = type.caption, color = palette.detailInk,
            maxLines = if (showFullPath) Int.MAX_VALUE else 1,
            overflow = if (showFullPath) TextOverflow.Clip else TextOverflow.MiddleEllipsis)
    }
}

/** Equal paths can open in different engines. Include the engine in both the choice and the selected directory. */
@Composable
internal fun workspaceLine(row: NewAgentWorkspaceRow): String {
    val kind = stringResource(when (row.kind) {
        NewAgentWorkspaceKind.Main -> R.string.agents_workspace_main
        NewAgentWorkspaceKind.Worktree -> R.string.agents_repo_worktree
        NewAgentWorkspaceKind.Folder -> R.string.agents_workspace_folder
    })
    val branch = row.branch?.let { stringResource(R.string.agents_workspace_kind_branch, kind, it) } ?: kind
    return HostingEngine.fromId(row.workspace.source)?.let {
        stringResource(R.string.agents_workspace_kind_branch, it.displayName, branch)
    } ?: branch
}
