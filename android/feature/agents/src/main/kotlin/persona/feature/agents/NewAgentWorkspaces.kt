package persona.feature.agents

import persona.core.contracts.api.AgentWorkspace
import persona.core.contracts.api.AgentWorkspaceCatalog
import persona.core.domain.sort.WorkspaceProject
import persona.core.domain.sort.groupedProject

/** What a catalog workspace is to the person picking it (#7259): its main checkout, another worktree, or a plain folder. */
internal enum class NewAgentWorkspaceKind { Main, Worktree, Folder }

internal enum class WorkspaceRead { Idle, Loading, Failed }

/**
 * One workspace New Agent offers: [title] its first line, [kind] and [branch] (only a Git row's branch that is not its
 * title) the second. Starting in it sends the [workspace]'s `source_id`, `source` and `cwd`.
 */
internal data class NewAgentWorkspaceRow(
    val workspace: AgentWorkspace,
    val title: String,
    val kind: NewAgentWorkspaceKind,
    val branch: String?,
)

/** A project's workspaces under its [heading]; null: the last group, "Other workspaces". */
internal data class NewAgentWorkspaceSection(
    val key: String, val heading: String?, val rows: List<NewAgentWorkspaceRow>, val project: WorkspaceProject? = null,
)

/**
 * New Agent's workspace choice (#7259), the same rule as iOS and the web: the selected computer's Orca and Paseo
 * workspaces that can take an agent now, in host project groups, then by project name, with "Other workspaces" last. Each project's
 * main checkout first, then its worktrees, then its folders.
 */
internal object NewAgentWorkspaces {
    /** The engines whose workspaces a new agent can start in from here; herdr spaces and folders are picked otherwise. */
    val SOURCES = setOf("orca", "paseo")

    // A failed source can leave cached rows in the response. They are useful for browsing but
    // should not be offered for a new start. An unscoped failure cannot vouch for any source.
    fun choices(catalog: AgentWorkspaceCatalog, machineId: String): List<NewAgentWorkspaceSection> {
        if (catalog.unscopedFailure || !catalog.complete && catalog.failedSources.isEmpty()) return emptyList()
        return sections(catalog.workspaces.filterNot { it.source in catalog.failedSources }, machineId)
    }

    /** One local search over the visible catalog, keeping the project's original ordering and exact row identities. */
    fun search(sections: List<NewAgentWorkspaceSection>, query: String): List<NewAgentWorkspaceSection> {
        val terms = query.trim().takeIf { it.isNotEmpty() }?.split(whitespace) ?: return sections
        return sections.mapNotNull { section ->
            val matches = section.rows.filter { row ->
                val workspace = row.workspace
                terms.all { term ->
                    section.project?.group?.name?.contains(term, ignoreCase = true) == true ||
                        section.heading?.contains(term, ignoreCase = true) == true ||
                        row.title.contains(term, ignoreCase = true) || workspace.source.contains(term, ignoreCase = true) ||
                        workspace.cwd.contains(term, ignoreCase = true) || row.branch?.contains(term, ignoreCase = true) == true
                }
            }
            if (matches.isEmpty()) null else section.copy(rows = matches)
        }
    }

    private val whitespace = Regex("\\s+")

    fun sections(rows: List<AgentWorkspace>, machineId: String): List<NewAgentWorkspaceSection> {
        val offered = rows.filter { it.machineId == machineId && it.source in SOURCES && it.sourceId.isNotBlank() }
            .groupBy { it.source to it.sourceId }.values.mapNotNull { group ->
                val row = group.first()
                row.takeIf { it.available != false && it.online != false && it.cwd.isNotBlank() && group.all { other -> other == row } }
            }
        if (offered.isEmpty()) return emptyList()
        val projects = offered.groupBy { row ->
            // Standalone folders can share one placeholder project ID. Each has its own source identity and group.
            if (row.source == ORCA_KIND && kind(row) == NewAgentWorkspaceKind.Folder && row.groupedProject != null) "${row.source}\u0000folder\u0000${row.sourceId}"
            else row.projectId?.takeIf(String::isNotBlank)?.let { "${row.source}\u0000$it" }
        }
        val named = mutableListOf<NewAgentWorkspaceSection>()
        val other = mutableListOf<AgentWorkspace>()
        for ((key, members) in projects) {
            val first = members.first()
            val placement = first.groupedProject?.takeIf { p -> members.all { it.groupedProject == p } }
            val heading = if (first.source == ORCA_KIND && kind(first) == NewAgentWorkspaceKind.Folder && placement != null)
                title(first) else key?.let { heading(members) }
            if (key == null || heading == null) other += members
            else named += NewAgentWorkspaceSection(key, heading, ordered(members), placement)
        }
        val sorted = named.sortedWith(compareBy(WorkspaceProject.groupedFirst) { section: NewAgentWorkspaceSection -> section.project }
            .thenBy(String.CASE_INSENSITIVE_ORDER) { it.heading.orEmpty() }.thenBy { it.key })
        return if (other.isEmpty()) sorted else sorted + NewAgentWorkspaceSection("other", null, ordered(other))
    }

    fun kind(row: AgentWorkspace): NewAgentWorkspaceKind = when {
        row.workspaceKind == "folder" || row.workspaceKind == "folder-workspace" -> NewAgentWorkspaceKind.Folder
        row.isMain == true -> NewAgentWorkspaceKind.Main
        else -> NewAgentWorkspaceKind.Worktree
    }

    /** Its title, else its branch, else its folder's name. */
    fun title(row: AgentWorkspace): String = row.title.trim().ifEmpty { row.branch?.trim().orEmpty() }.ifEmpty { lastElement(row.cwd) }

    fun row(workspace: AgentWorkspace): NewAgentWorkspaceRow {
        val title = title(workspace)
        val kind = kind(workspace)
        val branch = workspace.branch?.trim()?.takeIf { kind != NewAgentWorkspaceKind.Folder && it.isNotEmpty() && it != title }
        return NewAgentWorkspaceRow(workspace, title, kind, branch)
    }

    /** The project's name, else its folder's name; null when it has neither (its rows go to "Other workspaces"). */
    private fun heading(members: List<AgentWorkspace>): String? =
        members.firstNotNullOfOrNull { it.projectName?.trim()?.takeIf(String::isNotEmpty) }
            ?: members.firstNotNullOfOrNull { row -> row.projectPath?.let(::lastElement)?.takeIf(String::isNotEmpty) }

    private fun ordered(members: List<AgentWorkspace>): List<NewAgentWorkspaceRow> = members.map(::row)
        .sortedWith(compareBy<NewAgentWorkspaceRow> { it.kind.ordinal }.thenBy(String.CASE_INSENSITIVE_ORDER) { it.title })

    private fun lastElement(path: String): String = path.trim().trimEnd('/', '\\').substringAfterLast('/').substringAfterLast('\\')
}
