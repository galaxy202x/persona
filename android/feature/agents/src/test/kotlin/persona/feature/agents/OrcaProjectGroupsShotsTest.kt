package persona.feature.agents

import android.graphics.Bitmap
import androidx.activity.ComponentActivity
import androidx.compose.runtime.CompositionLocalProvider
import androidx.compose.runtime.getValue
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.setValue
import androidx.compose.ui.graphics.asAndroidBitmap
import androidx.compose.ui.test.SemanticsNodeInteraction
import androidx.compose.ui.test.assertIsDisplayed
import androidx.compose.ui.test.captureToImage
import androidx.compose.ui.test.hasAnyAncestor
import androidx.compose.ui.test.hasSetTextAction
import androidx.compose.ui.test.isDialog
import androidx.compose.ui.test.junit4.createAndroidComposeRule
import androidx.compose.ui.test.onNodeWithContentDescription
import androidx.compose.ui.test.onNodeWithText
import androidx.compose.ui.test.onRoot
import androidx.compose.ui.test.performClick
import androidx.compose.ui.test.performTextReplacement
import androidx.lifecycle.viewModelScope
import androidx.test.ext.junit.runners.AndroidJUnit4
import kotlinx.coroutines.cancel
import org.junit.Assert.assertEquals
import org.junit.Assert.assertTrue
import org.junit.Rule
import org.junit.Test
import org.junit.runner.RunWith
import org.robolectric.annotation.Config
import org.robolectric.annotation.GraphicsMode
import persona.core.contracts.Machine
import persona.core.contracts.Session
import persona.core.contracts.api.AgentWorkspace
import persona.core.contracts.api.WorktreeManagement
import persona.core.designsystem.AppStyle
import persona.core.designsystem.HomeChrome
import persona.core.designsystem.LocalHomeChrome
import persona.core.designsystem.PersonaTheme
import persona.core.domain.sort.AgentGrouping
import java.io.File

@RunWith(AndroidJUnit4::class)
@Config(sdk = [35], qualifiers = "en-w390dp-h900dp-xhdpi")
@GraphicsMode(GraphicsMode.Mode.NATIVE)
class OrcaProjectGroupsShotsTest {
    @get:Rule val rule = createAndroidComposeRule<ComponentActivity>()

    private fun workspace(project: String, branch: String, group: String, order: Int, position: Int): AgentWorkspace {
        val folder = "/code/$project"
        val path = if (branch == "main") folder else "/checkouts/$project/$branch"
        return AgentWorkspace(machineId = "box", source = "orca", sourceId = "$project::$path", cwd = path, title = branch,
            projectId = project, projectName = project, projectPath = folder, workspaceKind = "git", branch = branch,
            isMain = branch == "main", projectGroupId = "group-$order", projectGroupName = group,
            projectGroupOrder = order, projectOrder = position, online = true, available = true)
    }

    private val catalog = listOf(
        workspace("Atlas", "main", "Travel", 1, 1),
        workspace("Atlas", "itinerary", "Travel", 1, 1),
        workspace("Budget", "review", "Travel", 1, 2),
        workspace("Journal", "draft", "Writing", 2, 1),
        workspace("Notes", "hidden", "Writing", 2, 2).copy(hiddenByDirectory = true),
    )
    private val flat = catalog.map { it.copy(projectGroupId = null, projectGroupName = null, projectGroupOrder = null, projectOrder = null) }
    private var dark by mutableStateOf(false)

    private fun capture(node: SemanticsNodeInteraction, label: String) {
        val directory = File(System.getProperty("persona.shots") ?: "build/orca-group-shots").also { it.mkdirs() }
        for (night in listOf(false, true)) {
            rule.runOnIdle { dark = night }
            rule.waitForIdle()
            val image = node.captureToImage().asAndroidBitmap()
            directory.resolve("$label-${if (night) "dark" else "light"}.png").outputStream().use {
                assertTrue(image.compress(Bitmap.CompressFormat.PNG, 100, it))
            }
        }
    }

    @Test fun glass() = groups(AppStyle.Glass)
    @Test fun board() = groups(AppStyle.Board)
    @Test fun brief() = groups(AppStyle.Brief)

    private fun groups(style: AppStyle) {
        val service = object : PaseoCatalogTestService() {
            override val worktrees: WorktreeManagement = FakeWorktrees()
        }.apply { rows = flat }
        val sessions = listOf(0 to "Check the route", 2 to "Estimate travel costs", 3 to "Review the introduction").map { (i, title) ->
            val row = catalog[i]
            Session("box", row.sourceId, title = title, cwd = row.cwd, repoRoot = row.projectPath, worktree = row.cwd,
                branch = row.branch, spaceKind = "orca", spaceId = row.sourceId, spaceName = row.projectName,
                status = "working", state = "working")
        }
        val model = agentsModel(sessions, listOf(Machine("box", "Studio", online = true, engine = "orca")))
        try {
            rule.setContent {
                PersonaTheme(style = style, darkTheme = dark, reduceMotion = true) {
                    CompositionLocalProvider(LocalAgentCreationService provides service,
                        LocalHomeChrome provides HomeChrome(emptyList(), "Agents", onSelect = {}, leading = {})) {
                        AgentsScreen(model, NoNavigation, AgentsMetadata())
                    }
                }
            }
            for (mode in listOf(AgentGrouping.MachineSpace, AgentGrouping.Repo)) {
                rule.runOnIdle { model.grouping(mode) }
                for (enabled in listOf(false, true)) {
                    rule.runOnIdle {
                        service.rows = if (enabled) catalog else flat
                        model.refreshWorkspaceCatalog()
                    }
                    rule.waitUntil(10_000) {
                        val page = model.page.value
                        page.preferences.grouping == mode && page.list.groups.flatMap { it.rows }.size == sessions.size &&
                            page.list.groups.any { it.workspaceProject != null } == enabled
                    }
                    if (enabled) rule.onNodeWithText("Travel").assertIsDisplayed()
                    else rule.onNodeWithText("Travel").assertDoesNotExist()
                    val phase = if (enabled) "after" else "before"
                    capture(rule.onRoot(), "$phase-${style.name}-${mode.name}")
                }
            }
            assertEquals(listOf(catalog[1]), model.page.value.list.groups.mapNotNull { it.worktree?.emptyWorkspace })
            rule.onNodeWithContentDescription("itinerary", substring = true).performClick()
            rule.onNodeWithText(rule.activity.getString(R.string.agents_worktree_copy_path)).assertIsDisplayed()
        } finally {
            model.viewModelScope.cancel()
        }
    }

    @Test fun pickerSearchUsesTheGroupAndPreservesTheSelectedWorkspace() {
        var rows by mutableStateOf(flat)
        var picked: AgentWorkspace? = null
        rule.setContent {
            PersonaTheme(style = AppStyle.Glass, darkTheme = dark, reduceMotion = true) {
                NewAgentWorkspaceSheet(NewAgentState(initialized = true, machineId = "box",
                    workspaces = NewAgentWorkspaces.sections(rows.dropLast(1), "box")), onPick = { picked = it }, onDismiss = {})
            }
        }
        capture(rule.onNode(isDialog()), "before-picker")
        rule.runOnIdle { rows = catalog }
        rule.onNodeWithText("Travel").assertIsDisplayed()
        capture(rule.onNode(isDialog()), "after-picker")
        rule.onNode(hasSetTextAction() and hasAnyAncestor(isDialog())).performTextReplacement("travel Itinerary")
        rule.onNodeWithText("itinerary").assertIsDisplayed().performClick()
        assertEquals(catalog[1], picked)
    }
}
