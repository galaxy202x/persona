package persona.core.contracts.api

import persona.core.contracts.generated.ProjectGroupID
import persona.core.contracts.generated.WorkspaceProjectID

/** A local edit applies to the snapshot the person reviewed. Only an explicit Ungroup removes membership. */
sealed interface ProjectGroupChange {
    val revision: String

    data class Create(override val revision: String, val name: String, val parentId: ProjectGroupID?) : ProjectGroupChange
    data class Rename(override val revision: String, val groupId: ProjectGroupID, val name: String) : ProjectGroupChange
    data class ConfirmDelete(override val revision: String, val groupId: ProjectGroupID) : ProjectGroupChange
    data class Move(override val revision: String, val projectId: WorkspaceProjectID, val groupId: ProjectGroupID) : ProjectGroupChange
    data class Ungroup(override val revision: String, val projectId: WorkspaceProjectID) : ProjectGroupChange
}
