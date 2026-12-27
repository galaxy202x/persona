package persona.feature.agents

import kotlinx.coroutines.CancellationException
import kotlinx.coroutines.CoroutineScope
import kotlinx.coroutines.currentCoroutineContext
import kotlinx.coroutines.ensureActive
import kotlinx.coroutines.flow.MutableStateFlow
import kotlinx.coroutines.flow.asStateFlow
import kotlinx.coroutines.launch
import persona.core.contracts.api.ProjectGroupChange
import persona.core.contracts.api.WorktreeManagement
import persona.core.contracts.generated.ProjectGroupID
import persona.core.contracts.generated.ProjectGroupsResult
import persona.core.contracts.generated.ProjectGroupWorkspaceID
import persona.core.contracts.generated.WorkspaceProjectEntry
import persona.core.contracts.generated.WorkspaceProjectGroup
import persona.core.contracts.generated.WorkspaceProjectID
import persona.core.designsystem.UiText
import persona.core.designsystem.failureReasonText

internal enum class GroupEdit { Move, Create, Rename, Delete }

/** A missing selection is distinct from the explicit "No group" choice. */
internal sealed interface GroupDestination {
    data object Ungrouped : GroupDestination
    data class Named(val id: ProjectGroupID) : GroupDestination
}

internal data class ProjectGroupDraft(
    val mode: GroupEdit = GroupEdit.Move,
    val projectId: WorkspaceProjectID? = null,
    val destination: GroupDestination? = null,
    val parentId: ProjectGroupID? = null,
    val createName: String = "",
    val groupId: ProjectGroupID? = null,
    val renameName: String = "",
) {
    fun select(project: WorkspaceProjectEntry) = copy(projectId = project.id, destination = null)
    fun select(group: WorkspaceProjectGroup) = copy(groupId = group.id, renameName = group.name)

    fun change(catalog: ProjectGroupsResult): ProjectGroupChange? {
        val revision = catalog.revision.takeIf(String::isNotBlank) ?: return null
        fun group(id: ProjectGroupID?) = catalog.groups.singleOrNull { it.id == id }
        return when (mode) {
            GroupEdit.Move -> {
                val project = catalog.projects.singleOrNull { it.id == projectId } ?: return null
                when (val to = destination) {
                    null -> null
                    GroupDestination.Ungrouped -> if (project.groupId == null) null else ProjectGroupChange.Ungroup(revision, project.id)
                    is GroupDestination.Named -> group(to.id)?.takeIf { it.id != project.groupId }
                        ?.let { ProjectGroupChange.Move(revision, project.id, it.id) }
                }
            }
            GroupEdit.Create -> if (createName.isBlank() || parentId != null && group(parentId) == null) null
                else ProjectGroupChange.Create(revision, createName.trim(), parentId)
            GroupEdit.Rename -> group(groupId)?.takeIf { renameName.isNotBlank() && it.name != renameName.trim() }
                ?.let { ProjectGroupChange.Rename(revision, it.id, renameName.trim()) }
            GroupEdit.Delete -> group(groupId)?.takeIf { it.canDelete }?.let { ProjectGroupChange.ConfirmDelete(revision, it.id) }
        }
    }
}

internal data class ProjectGroupState(
    val catalog: ProjectGroupsResult? = null,
    val draft: ProjectGroupDraft = ProjectGroupDraft(),
    val busy: Boolean = false,
    val error: UiText? = null,
    val saved: Boolean = false,
) {
    val change: ProjectGroupChange? get() = if (busy || error != null) null else catalog?.let(draft::change)
}

/** One open form for a single computer and workspace. Only a fresh list can unlock a failed write. */
internal class ProjectGroupEditor(
    private val api: WorktreeManagement,
    private val target: WorktreeTarget,
    private val scope: CoroutineScope,
    private val gate: () -> WorktreeGate,
    private val changed: () -> Unit,
) {
    private val workspaceId = ProjectGroupWorkspaceID(target.workspaceId)
    private val mutable = MutableStateFlow(ProjectGroupState())
    val state = mutable.asStateFlow()

    fun update(draft: ProjectGroupDraft) {
        val old = mutable.value
        if (!old.busy) mutable.value = old.copy(draft = draft, saved = false)
    }

    fun refresh() = run(null)

    /** A confirmation from the previous selection or revision cannot commit a new target. */
    fun confirm(reviewed: ProjectGroupChange) {
        if (reviewed == mutable.value.change) run(reviewed)
    }

    private fun run(change: ProjectGroupChange?) {
        val old = mutable.value
        if (old.busy) return
        val access = gate()
        val source = access.workspace
        if (!access.writable || source == null || WorktreeTarget.of(source).key != target.key) {
            mutable.value = old.copy(error = UiText.Res(access.reason ?: R.string.agents_worktree_invalidated))
            return
        }
        mutable.value = old.copy(busy = true, saved = false)
        scope.launch {
            val fresh = try {
                api.projectGroups(target.machineId, workspaceId, change).also { currentCoroutineContext().ensureActive() }
            } catch (cancelled: CancellationException) {
                mutable.value = old.copy(saved = false, error = UiText.Res(R.string.agents_groups_reload))
                throw cancelled
            } catch (failure: Exception) {
                mutable.value = old.copy(saved = false, error = failureReasonText(failure))
                return@launch
            }
            val draft = when {
                old.catalog == null -> {
                    val sourceId = source.projectId?.let(::WorkspaceProjectID)
                    val project = fresh.projects.singleOrNull { it.id == sourceId }
                    val group = fresh.groups.singleOrNull { it.id == project?.groupId }
                    ProjectGroupDraft(projectId = project?.id, groupId = group?.id, renameName = group?.name.orEmpty())
                }
                change == null -> old.draft
                else -> {
                    val selected = fresh.groups.singleOrNull { it.id == (fresh.changedGroupId ?: old.draft.groupId) }
                    val destination = if (change is ProjectGroupChange.Create && selected?.id == fresh.changedGroupId)
                        selected?.let { GroupDestination.Named(it.id) } else null
                    ProjectGroupDraft(projectId = old.draft.projectId, destination = destination,
                        groupId = selected?.id, renameName = selected?.name.orEmpty())
                }
            }
            mutable.value = ProjectGroupState(fresh, draft, saved = change != null)
            if (change != null || old.error != null) changed()
        }
    }
}
