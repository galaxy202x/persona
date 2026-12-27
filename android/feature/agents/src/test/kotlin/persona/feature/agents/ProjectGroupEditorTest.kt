package persona.feature.agents

import kotlinx.coroutines.CompletableDeferred
import kotlinx.coroutines.test.runTest
import kotlinx.coroutines.test.runCurrent
import org.junit.Assert.*
import org.junit.Test
import persona.core.contracts.api.ProjectGroupChange
import persona.core.contracts.api.WorktreeManagement
import persona.core.contracts.generated.ProjectGroupID
import persona.core.contracts.generated.ProjectGroupsResult
import persona.core.contracts.generated.ProjectGroupWorkspaceID
import persona.core.contracts.generated.WorkspaceProjectEntry
import persona.core.contracts.generated.WorkspaceProjectGroup
import persona.core.contracts.generated.WorkspaceProjectID
import persona.feature.agents.FakeWorktrees.Companion.machine
import persona.feature.agents.FakeWorktrees.Companion.rows
import persona.feature.agents.FakeWorktrees.Companion.target

internal class GroupHost : WorktreeManagement by FakeWorktrees() {
    val mobile = WorkspaceProjectGroup(ProjectGroupID("mobile"), "Mobile", "Design / Mobile", true, 1)
    val first = WorkspaceProjectGroup(ProjectGroupID("docs"), "Notes", "Notes", true, 0)
    val second = first.copy(id = ProjectGroupID("other"))
    val design = WorkspaceProjectGroup(ProjectGroupID("design"), "Design", "Design", false, 0)
    val app = WorkspaceProjectEntry(WorkspaceProjectID("repo"), "Calendar", "/code/calendar", mobile.id)
    val book = WorkspaceProjectEntry(WorkspaceProjectID("book"), "Journal", "/code/journal")
    val catalog = ProjectGroupsResult("v1", listOf(design, mobile, first, second), listOf(app, book))
    val requests = mutableListOf<ProjectGroupChange?>()
    var answer: suspend (ProjectGroupChange?) -> ProjectGroupsResult = { catalog }

    override suspend fun projectGroups(
        machineId: String, workspaceId: ProjectGroupWorkspaceID, change: ProjectGroupChange?,
    ): ProjectGroupsResult {
        assertEquals(machine.id, machineId)
        assertEquals(ProjectGroupWorkspaceID(target.workspaceId), workspaceId)
        requests += change
        return answer(change)
    }
}

@OptIn(kotlinx.coroutines.ExperimentalCoroutinesApi::class)
class ProjectGroupEditorTest {
    private val api = GroupHost()
    private var gate = WorktreeGates.resolve(target, rows, listOf(machine), WorktreeAccess.Full)

    @Test fun formUsesHostOrderCountsAndExactIdsEvenForDuplicatePaths() {
        val labels = groupLabels(api.catalog.groups, " · ")
        assertEquals(listOf("Design", "Design / Mobile", "1 · Notes", "2 · Notes"), labels.values.toList())
        val draft = ProjectGroupDraft(projectId = api.app.id)
        fun change(value: ProjectGroupDraft) = value.change(api.catalog)
        assertNull(change(draft))
        assertNull(change(draft.copy(destination = GroupDestination.Named(ProjectGroupID("gone")))))
        assertNull(change(draft.copy(destination = GroupDestination.Named(api.mobile.id))))
        assertEquals(ProjectGroupChange.Move("v1", api.app.id, api.second.id), change(draft.copy(destination = GroupDestination.Named(api.second.id))))
        assertEquals(ProjectGroupChange.Ungroup("v1", api.app.id), change(draft.copy(destination = GroupDestination.Ungrouped)))
        assertNull(change(draft.select(api.book).copy(destination = GroupDestination.Ungrouped)))
        val make = draft.copy(mode = GroupEdit.Create, createName = " Leaf ")
        assertEquals(ProjectGroupChange.Create("v1", "Leaf", null), change(make))
        assertEquals(ProjectGroupChange.Create("v1", "Leaf", api.design.id), change(make.copy(parentId = api.design.id)))
        assertNull(change(make.copy(parentId = ProjectGroupID("gone"))))
        val rename = draft.copy(mode = GroupEdit.Rename).select(api.mobile)
        assertNull(change(rename))
        assertEquals(ProjectGroupChange.Rename("v1", api.mobile.id, "Phone"), change(rename.copy(renameName = "Phone")))
        assertNull(change(draft.copy(mode = GroupEdit.Delete).select(api.design)))
    }

    @Test fun aLostWriteLocksTheDraftUntilAnExplicitReadAndNeverReplaysTheConfirmation() = runTest {
        var changed = 0
        val editor = ProjectGroupEditor(api, target, this, { gate }) { changed++ }
        editor.refresh()
        runCurrent()
        assertEquals(api.app.id, editor.state.value.draft.projectId)
        val draft = editor.state.value.draft.copy(mode = GroupEdit.Rename, renameName = "Phone")
        editor.update(draft)
        val pending = CompletableDeferred<ProjectGroupsResult>()
        api.answer = { pending.await() }
        val first = requireNotNull(editor.state.value.change)
        editor.confirm(first)
        assertTrue(editor.state.value.busy)
        editor.confirm(first)
        editor.refresh()
        runCurrent()
        pending.completeExceptionally(IllegalStateException("connection lost"))
        runCurrent()
        assertNotNull(editor.state.value.error)
        assertNull(editor.state.value.change)
        editor.confirm(first)
        runCurrent()
        assertEquals(listOf(null, first), api.requests)
        assertEquals(0, changed)

        api.answer = { api.catalog.copy(revision = "v2") }
        editor.refresh()
        runCurrent()
        assertEquals(draft, editor.state.value.draft)
        val next = ProjectGroupChange.Rename("v2", api.mobile.id, "Phone")
        assertEquals(next, editor.state.value.change)
        editor.confirm(first)
        runCurrent()
        assertEquals(listOf(null, first, null), api.requests)
        editor.confirm(next)
        runCurrent()
        assertEquals(2, changed)
        assertEquals(next, api.requests.last())
        assertTrue(editor.state.value.saved)
    }

    @Test fun anUnavailableTargetOrADifferentConfirmationCannotEdit() = runTest {
        val editor = ProjectGroupEditor(api, target, this, { gate }) {}
        editor.refresh()
        runCurrent()
        editor.update(editor.state.value.draft.copy(mode = GroupEdit.Delete))
        val first = requireNotNull(editor.state.value.change)
        editor.update(editor.state.value.draft.select(api.second))
        editor.confirm(first)
        runCurrent()
        assertEquals(listOf(null), api.requests)
        gate = WorktreeGates.resolve(target, rows, listOf(machine), WorktreeAccess.ReadOnly)
        editor.confirm(requireNotNull(editor.state.value.change))
        runCurrent()
        assertNull(editor.state.value.change)
        assertNotNull(editor.state.value.error)
        assertEquals(listOf(null), api.requests)
    }
}
