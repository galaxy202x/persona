package persona.core.domain.sort

import persona.core.contracts.api.AgentWorkspace

/** A source's named project group and the position of one project in it. Only the host supplies this grouping. */
data class WorkspaceProject(
    val group: Group,
    val order: Int,
) {
    data class Group(val machine: String, val source: String, val id: String, val name: String, val order: Int)

    companion object {
        /** Preserve host order even for identically named groups. Ungrouped projects keep their existing sort. */
        val groupedFirst: Comparator<WorkspaceProject?> = nullsLast(
            compareBy<WorkspaceProject> { it.group.order }.thenBy { it.group.source }.thenBy { it.group.id }.thenBy { it.order }
        )
    }
}

val AgentWorkspace.groupedProject: WorkspaceProject?
    get() {
        val id = projectGroupId?.takeIf(String::isNotBlank) ?: return null
        val name = projectGroupName?.trim()?.takeIf(String::isNotEmpty) ?: return null
        val rank = projectGroupOrder?.takeIf { it > 0 } ?: return null
        val position = projectOrder?.takeIf { it > 0 } ?: return null
        return WorkspaceProject(WorkspaceProject.Group(machineId, source, id, name, rank), position)
    }

/**
 * Pins stay ahead of ordinary projects. For an activity sort the first matching project's position
 * puts the group on the list, and the order inside it stays the user's. Structural uses both host ranks.
 */
internal fun <T> List<T>.inProjectGroups(structural: Boolean, place: (T) -> WorkspaceProject?): List<T> {
    if (none { place(it) != null }) return this
    if (structural) return sortedWith(compareBy(WorkspaceProject.groupedFirst, place))
    val groups = groupBy { place(it)?.group }
    val seen = mutableSetOf<WorkspaceProject.Group>()
    return buildList {
        for (entry in this@inProjectGroups) {
            val group = place(entry)?.group
            if (group == null) add(entry)
            else if (seen.add(group)) addAll(groups.getValue(group))
        }
    }
}

/** A grouped Git worktree remains reachable even while empty. Folder workspaces can still name a live group. */
val AgentWorkspace.isGroupedOrcaWorktree: Boolean
    get() = source == "orca" && workspaceKind == "git" && machineId.isNotBlank() &&
        sourceId.isNotBlank() && cwd.isNotBlank() && groupedProject != null
