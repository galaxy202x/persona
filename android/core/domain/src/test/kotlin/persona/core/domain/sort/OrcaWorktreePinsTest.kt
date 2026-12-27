package persona.core.domain.sort

import org.junit.Assert.*
import org.junit.Test
import persona.core.contracts.JsonCodec
import persona.core.contracts.Machine
import persona.core.contracts.Session
import persona.core.contracts.api.AgentWorkspace

/**
 * #19323: a worktree pinned in Orca comes first in By repository, with the pin mark, its repository ahead of the unpinned
 * ones, in the hub's order (`pin_order`); Orca's worktrees stay placed by their paths.
 */
class OrcaWorktreePinsTest {
    private val machine = Machine("computer", "Computer", online = true, engine = "orca")
    private val repo = "/code/app"
    private fun orca(name: String, order: Int? = null, main: Boolean = false, project: String = repo) = AgentWorkspace(
        id = "computer/orca/$name", machineId = machine.id, source = "orca", sourceId = "repo::$project/$name".takeUnless { main } ?: "repo::$project",
        title = name, cwd = if (main) project else "/home/me/orca/workspaces/app/$name", projectId = "repo", projectName = "app",
        projectPath = project, isMain = main, workspaceKind = "git", branch = name, pinOrder = order, online = true, available = true)
    private fun session(id: String, w: AgentWorkspace, state: String = "idle") = AgentSession(Session(machineId = machine.id,
        sessionId = id, title = id, cwd = w.cwd, state = state, status = state, repoRoot = w.projectPath, worktree = w.cwd,
        branch = w.branch, spaceKind = "orca", spaceId = w.sourceId))

    @Test fun pinOrderDecodesAndOnlyAPositiveOrderOrAValidTimeIsAPin() {
        assertEquals(2, JsonCodec.decodeFromString<AgentWorkspace>("""{"source":"orca","pin_order":2}""").pinOrder)
        assertNull(JsonCodec.decodeFromString<AgentWorkspace>("""{"source":"orca"}""").pinOrder)
        assertNull(orca("zero", 0).nativePin)
        assertNull(orca("negative", -1).nativePin)
        assertTrue(orca("first", 1).nativePin!! < orca("second", 2).nativePin!!)
        // The hub's number wins over Paseo's time; an older hub's time still pins.
        val timed = AgentWorkspace(source = "paseo", pinnedAt = "2026-11-16T10:00:00Z")
        assertNotNull(timed.nativePin)
        assertEquals(orca("x", 3).nativePin, timed.copy(pinOrder = 3).nativePin)
        assertFalse(orca("plain").isPinnedOrcaWorktree)
        assertTrue(orca("pinned", 1).isPinnedOrcaWorktree)
        assertFalse(orca("pinned", 1).copy(source = "paseo").isPinnedOrcaWorktree)
    }

    @Test fun pinnedOrcaWorktreesComeFirstInTheHubsOrderAndLiftTheirRepository() {
        val second = orca("second", 2)
        val first = orca("first", 1)
        val plain = orca("a-plain")
        val main = orca("main", main = true)
        val other = AgentSession(Session(machineId = machine.id, sessionId = "other", cwd = "/code/aaa", state = "idle", status = "idle"))
        val rows = listOf(session("in-second", second), session("in-plain", plain), session("in-main", main), other)
        val repos = agentRepos(rows, listOf(second, first, plain, main))
        assertEquals(listOf(repo, "/code/aaa"), repos.map { it.path })
        val trees = repos.first().worktrees
        // The empty pinned worktree is listed too, in its repository; then the main checkout, then by name.
        assertEquals(listOf("first", "second", "main", "a-plain"), trees.map { it.name })
        assertTrue(trees.first().members.isEmpty())
        assertEquals(listOf("in-second"), trees[1].members.map { it.session.sessionId })
        assertEquals(trees.map { it.id }.distinct(), trees.map { it.id })
        // The pinned trees keep the ids their paths give them, so a fold survives a pin or a session coming and going.
        val unpinned = agentRepos(rows, listOf(second.copy(pinOrder = null), first.copy(pinOrder = null), plain, main))
        assertEquals(listOf("/code/aaa", repo), unpinned.map { it.path })
        assertEquals(listOf("main", "a-plain", "second"), unpinned.last().worktrees.map { it.name })
        assertEquals(trees[1].id, unpinned.last().worktrees.last().id)
        assertTrue(unpinned.flatMap { it.worktrees }.none { it.pin != null })
    }

    @Test fun theListShowsThePinMarkAndKeepsAnEmptyPinnedWorktreeOfAnOtherwiseQuietComputer() {
        val pinned = orca("pinned", 1)
        val busy = AgentSession(Session(machineId = machine.id, sessionId = "busy", cwd = "/code/aaa", state = "working", status = "working"))
        val settings = AgentListSettings(grouping = AgentGrouping.Repo, workspaces = listOf(pinned, orca("unpinned")))
        val list = buildAgentList(listOf(busy), listOf(machine), settings = settings)
        val pin = list.groups.single { it.worktree?.pinned == true }
        assertTrue(pin.rows.isEmpty())
        assertEquals(pinned, pin.worktree?.emptyPin)
        assertEquals(list.machines.single().groups.first(), pin.under)
        assertTrue(list.groups.none { it.id.contains("unpinned") })
        assertTrue(buildAgentList(emptyList(), listOf(machine), settings = settings).groups.any { it.worktree?.pinned == true })
        // A search or a state filter still applies: an empty pinned worktree they do not match is left out.
        assertTrue(buildAgentList(listOf(busy), listOf(machine), settings = settings.copy(query = "busy")).groups.none { it.worktree?.pinned == true })
        assertTrue(buildAgentList(listOf(busy), listOf(machine), settings = settings.copy(quick = AgentQuickFilter.Working))
            .groups.none { it.worktree?.pinned == true })
        // A shown Orca session keeps its worktree's pin under a filter.
        val working = session("working", pinned, "working")
        assertTrue(buildAgentList(listOf(working), listOf(machine), settings = settings.copy(quick = AgentQuickFilter.Working))
            .groups.any { it.worktree?.pinned == true && it.rows.map { row -> row.session.sessionId } == listOf("working") })
    }

    @Test fun twoPinsSharingAFolderHaveDistinctKeysAndTheCorrectTargets() {
        val first = orca("first", 1)
        val second = orca("second", 2).copy(cwd = first.cwd)
        val settings = AgentListSettings(grouping = AgentGrouping.Repo, workspaces = listOf(first, second))
        val empty = buildAgentList(emptyList(), listOf(machine), settings = settings).groups
        assertEquals(empty.size, empty.map { it.id }.distinct().size)
        assertEquals(listOf(first, second), empty.mapNotNull { it.worktree?.emptyPin })
        val occupied = buildAgentList(listOf(session("running", first, "working")), listOf(machine), settings = settings).groups
        assertEquals(occupied.size, occupied.map { it.id }.distinct().size)
        assertEquals(listOf(second), occupied.mapNotNull { it.worktree?.emptyPin })
        assertNull(occupied.single { it.rows.isNotEmpty() }.worktree?.emptyPin)
    }

    @Test fun aDifferentWorkspaceAtTheSameFolderCannotTakeThePinOrItsMenu() {
        val pin = orca("pinned", 1)
        val other = orca("other").copy(cwd = pin.cwd)
        val tree = agentRepos(listOf(session("other-session", other)), listOf(pin, other)).single().worktrees
        assertEquals(2, tree.size)
        assertEquals(pin, tree.first().workspace)
        assertTrue(tree.first().members.isEmpty())
        assertNull(tree.last().pin)
        assertEquals("other-session", tree.last().members.single().session.sessionId)
        assertNotEquals(tree.first().id, tree.last().id)
    }

    @Test fun theFolderFallbackIsOnlyForPinsWithoutAnExactSession() {
        val pin = orca("feature", 1)
        val legacy = pin.copy(sourceId = "")
        val old = session("old", legacy)
        val oldOnly = agentRepos(listOf(old), listOf(pin)).single().worktrees.single()
        assertEquals(pin.nativePin, oldOnly.pin)

        // The catalog and the session can disagree on the placement during a move.
        val moved = session("moved", pin.copy(cwd = "/code/other-checkout"))
        val trees = agentRepos(listOf(old, moved), listOf(pin)).single().worktrees
        assertEquals(2, trees.size)
        assertEquals("moved", trees.single { it.pin != null }.members.single().session.sessionId)
    }

    @Test fun aLonePinnedMainCheckoutKeepsItsOwnRowWithThePinMark() {
        val main = orca("main", 1, main = true).copy(branch = null) // unnamed: drawn as one level unless pinned
        val list = buildAgentList(listOf(session("agent", main)), listOf(machine),
            settings = AgentListSettings(grouping = AgentGrouping.Repo, workspaces = listOf(main)))
        assertTrue(list.groups.any { it.worktree?.pinned == true })
        val unpinned = buildAgentList(listOf(session("agent", main)), listOf(machine),
            settings = AgentListSettings(grouping = AgentGrouping.Repo, workspaces = listOf(main.copy(pinOrder = null))))
        assertTrue(unpinned.groups.none { it.worktree?.pinned == true })
    }

    @Test fun groupsFollowTheExactSourceAndKeepEmptyTreesReachableWithoutMintingPins() {
        val grouped = orca("release").copy(title = "Review notes", projectGroupId = "group", projectGroupName = "Library / Local",
            projectGroupOrder = 1, projectOrder = 2, projectName = "Planner")
        val empty = orca("test").copy(projectGroupId = "group", projectGroupName = "Library / Local",
            projectGroupOrder = 1, projectOrder = 2, projectName = "Planner")
        val working = session("working", grouped, "working")
        val settings = AgentListSettings(workspaces = listOf(grouped, empty, orca("plain")))
        fun list(choose: AgentListSettings) = buildAgentList(listOf(working), listOf(machine), settings = choose).groups
        val all = list(settings)
        val header = all.single { it.repo == RepoLevel.Repository }
        assertEquals("Library / Local", header.workspaceProject?.group?.name)
        assertEquals("Planner", header.title.shown)
        assertEquals("Review notes", all.single { it.rows.isNotEmpty() }.title.shown)
        assertEquals(listOf(empty), all.mapNotNull { it.worktree?.emptyWorkspace })
        assertTrue(all.none { it.worktree?.pinned == true })
        assertEquals(listOf(working.id), list(settings.copy(query = "library notes")).flatMap { it.rows }.map { it.id })
        assertEquals(listOf(empty), list(settings.copy(query = "Local test")).mapNotNull { it.worktree?.emptyWorkspace })
        assertTrue(list(settings.copy(query = "missing")).isEmpty())
        assertTrue(list(settings.copy(quick = AgentQuickFilter.Working)).none { it.worktree?.emptyWorkspace != null })
        val project = list(settings.copy(grouping = AgentGrouping.MachineSpace, query = "project:Library"))
        assertEquals(header.workspaceProject, project.single().workspaceProject)
        assertEquals(listOf(working.id), project.single().rows.map { it.id })
        val another = grouped.copy(machineId = "another")
        val acrossMachines = settings.copy(workspaces = listOf(another), query = "Library")
        assertEquals(listOf(another), list(acrossMachines).mapNotNull { it.worktree?.emptyWorkspace })
        assertTrue(list(acrossMachines).flatMap { it.rows }.isEmpty())
        assertTrue(list(acrossMachines.copy(machineFilter = machine.id)).isEmpty())
        assertTrue(list(settings.copy(workspaces = listOf(grouped.copy(sourceId = "different")), query = "Library")).flatMap { it.rows }.isEmpty())
    }

    @Test fun structuralOrderRespectsGroupThenProjectRankAfterPinsAndIgnoresMissingMetadata() {
        val sample = JsonCodec.decodeFromString<AgentWorkspace>("""{"source":"orca","project_group_id":"team",
            "project_group_name":"Team","project_group_order":1,"project_order":2}""")
        assertEquals("Team", sample.groupedProject?.group?.name)
        assertNull(sample.copy(projectOrder = 0).groupedProject)
        assertNull(sample.copy(projectGroupName = " ").groupedProject)
        val entries = listOf("A", "B", "C", "D").mapIndexed { i, key ->
            orca(key, if (i == 3) 1 else null, main = true, project = "/code/$key").copy(projectId = key, projectName = key,
                projectGroupId = if (i == 0) "other" else "team", projectGroupName = "Team",
                projectGroupOrder = if (i == 0) 2 else 1, projectOrder = 4 - i)
        }
        val sections = buildAgentList(emptyList(), listOf(machine),
            settings = AgentListSettings(sort = AgentSort.Structural, workspaces = entries)).groups
        assertEquals(listOf("D", "C", "B", "A"), sections.filter { it.repo == RepoLevel.Repository }.map { it.title.shown })
        assertEquals(entries.map { it.sourceId }.toSet(), sections.mapNotNull { it.worktree?.emptyWorkspace?.sourceId }.toSet())
        assertEquals(listOf("D"), sections.mapNotNull { it.worktree?.emptyPin?.projectId })
    }
}
