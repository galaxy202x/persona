package persona.feature.agents

import android.graphics.Bitmap
import androidx.activity.ComponentActivity
import androidx.compose.runtime.CompositionLocalProvider
import androidx.compose.runtime.getValue
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.setValue
import androidx.compose.ui.graphics.asAndroidBitmap
import androidx.compose.ui.test.*
import androidx.compose.ui.test.junit4.createAndroidComposeRule
import androidx.test.ext.junit.runners.AndroidJUnit4
import kotlinx.coroutines.MainScope
import kotlinx.coroutines.cancel
import kotlinx.coroutines.flow.MutableStateFlow
import org.junit.After
import org.junit.Assert.*
import org.junit.Rule
import org.junit.Test
import org.junit.runner.RunWith
import org.robolectric.annotation.Config
import org.robolectric.annotation.GraphicsMode
import persona.core.contracts.UIPlacementAccess
import persona.core.contracts.UIPlacementEditorState
import persona.core.contracts.UIPlacementSnapshot
import persona.core.contracts.api.ProjectGroupChange
import persona.core.contracts.generated.*
import persona.core.designsystem.AppStyle
import persona.core.designsystem.PersonaTheme
import persona.core.moduleapi.LocalUIPlacementState
import persona.core.moduleapi.SecondaryAction
import persona.core.moduleapi.SecondaryAction.WorktreeNewChild
import persona.core.moduleapi.SecondaryAction.WorktreeRename
import persona.core.moduleapi.SecondaryAction.WorktreeProjectGroups
import persona.core.moduleapi.SecondaryPlacement
import persona.core.moduleapi.UIPlacementFormFactor
import persona.feature.agents.FakeWorktrees.Companion.machine
import persona.feature.agents.FakeWorktrees.Companion.target
import java.io.File

@RunWith(AndroidJUnit4::class)
@GraphicsMode(GraphicsMode.Mode.NATIVE)
@Config(sdk = [35], qualifiers = "en-w360dp-h760dp-xhdpi")
class ProjectGroupSheetTest {
    @get:Rule val rule = createAndroidComposeRule<ComponentActivity>()
    private val scope = MainScope()
    private val host = GroupHost()
    private val placement = MutableStateFlow(UIPlacementEditorState())
    private var dark by mutableStateOf(false)
    private val owner = OrcaWorktreeActions(host, WorktreeActionsRegistry(scope)).apply {
        machines = listOf(machine)
        rows = FakeWorktrees.rows
        access = mapOf(machine.id to WorktreeAccess.Full)
    }

    @After fun close() = scope.cancel()

    private fun render(style: AppStyle, worktree: WorktreeTarget? = target, repository: Boolean = false) {
        var menu by mutableStateOf(true)
        rule.setContent {
            PersonaTheme(style = style, darkTheme = dark, reduceMotion = true) {
                CompositionLocalProvider(LocalUIPlacementState provides placement) {
                    if (menu) {
                        val entries = if (repository && worktree != null) owner.menuActions(worktree, section = true) else null
                        WorktreeMenuSheet(owner, worktree, "Calendar", entries) { menu = false }
                    }
                    OrcaWorktreeDialogs(owner)
                }
            }
        }
    }

    private fun showOnlyGroups() = configure(listOf(WorktreeProjectGroups))

    private fun configure(visible: List<SecondaryAction>) {
        val region = WorktreeProjectGroups.surface
        val baseline = listOf(UIPlacementBucket(UIPlacementScope("global"), region.region.id, entries = region.actions.map {
            UIPlacementEntry(it.id, UIPlacementBinding(hosts = listOf("android")), it.defaultVisibility)
        }))
        val form = UIPlacementFormFactor.Compact
        val choice = UIPlacementBucket(form.clientScope, region.region.id, entries = region.actions.map {
            UIPlacementEntry(it.id, visibility = if (it in visible) UIPlacementVisibility.More else UIPlacementVisibility.Hidden)
        }, order = visible.map { it.id })
        val snapshot = UIPlacementSnapshot(UIPlacementLayout(baseline = baseline, overrides = listOf(choice)),
            UIPlacementRecommendation("current", baseline))
        placement.value = UIPlacementEditorState(snapshot, UIPlacementAccess.Ready)
        assertTrue(owner.offersMenu(target, SecondaryPlacement(snapshot, form, region)))
    }

    @Test fun theOptInDoesNotExposeProjectGroupsOnAnotherEngine() {
        showOnlyGroups()
        render(AppStyle.Glass, worktree = null)
        rule.onNodeWithText("Manage project groups").assertDoesNotExist()
        assertTrue(host.requests.isEmpty())
    }

    @Test fun anExplicitChoiceDoesNotGrantAccess() {
        showOnlyGroups()
        owner.access = mapOf(machine.id to WorktreeAccess.ReadOnly)
        render(AppStyle.Glass)
        rule.onNodeWithText("Manage project groups").assertIsNotEnabled()
        assertTrue(host.requests.isEmpty())
    }

    @Test fun worktreeMenuUsesTheChosenOrderAndReset() = verifyOrder(repository = false)
    @Test fun collapsedRepositoryRetainsItsSectionWhenTheFirstActionChanges() = verifyOrder(repository = true)

    private fun verifyOrder(repository: Boolean) {
        val title = "Manage project groups"
        val rename = "Rename worktree…"
        val create = "New child worktree…"
        fun top(label: String) = rule.onNodeWithText(label).fetchSemanticsNode().boundsInRoot.top
        configure(listOf(WorktreeRename, WorktreeProjectGroups, WorktreeNewChild))
        render(AppStyle.Glass, repository = repository)
        assertTrue(top(rename) < top(title) && top(title) < top(create))
        configure(listOf(WorktreeProjectGroups, WorktreeRename))
        assertTrue(top(title) < top(rename))
        if (repository) assertTrue(top("Worktree") < top(title))
        showOnlyGroups()
        rule.onNodeWithText(title).assertIsEnabled()
        rule.onNodeWithText(rename).assertDoesNotExist()
        if (repository) rule.onNodeWithText("Worktree").assertIsDisplayed()
        placement.value = UIPlacementEditorState()
        rule.onNodeWithText(title).assertDoesNotExist()
        assertTrue(top(create) < top(rename))
        assertTrue(host.requests.isEmpty())
    }

    @Test fun glass() = workflow(AppStyle.Glass)
    @Test fun brief() = workflow(AppStyle.Brief)
    @Test fun board() = workflow(AppStyle.Board)

    private fun workflow(style: AppStyle) {
        val out = File("build/project-group-shots").also { it.mkdirs() }
        fun capture(name: String, sheet: SemanticsMatcher = isDialog()) {
            for (night in listOf(false, true)) {
                rule.runOnIdle { dark = night }
                rule.waitForIdle()
                val image = rule.onNode(sheet).captureToImage().asAndroidBitmap()
                out.resolve("${style.name}-$name-${if (night) "dark" else "light"}.png").outputStream().use {
                    assertTrue(image.compress(Bitmap.CompressFormat.PNG, 100, it))
                }
            }
        }
        var changes = 0
        owner.changed = { changes++ }
        render(style)
        rule.onNodeWithText("Manage project groups").assertDoesNotExist()
        capture("before")
        placement.value = agentPlacement(WorktreeProjectGroups, UIPlacementVisibility.More)
        rule.onNodeWithText("Manage project groups").assertIsDisplayed()
        capture("enabled")
        showOnlyGroups()
        rule.onNodeWithText("Rename worktree…").assertDoesNotExist()
        assertTrue(host.requests.isEmpty())
        rule.onNodeWithText("Manage project groups").performClick()
        rule.onNodeWithText("Current group · Design / Mobile").assertIsDisplayed()
        capture("move")
        rule.onNodeWithText("Project").performClick()
        rule.onNodeWithText("Journal").performClick()
        rule.onNodeWithText("Current group · No group").assertIsDisplayed()
        rule.onNodeWithText("Move to").performClick()
        capture("groups")
        rule.onNodeWithText("2 · Notes").performClick()
        rule.onNodeWithTag("groups.confirm").assertIsEnabled()
        rule.onNodeWithText("New").performClick()
        rule.onNodeWithText("Parent group").performClick()
        rule.onNodeWithText("Design").performClick()
        rule.onNode(hasSetTextAction()).performTextReplacement("Web")
        capture("new")
        rule.onNodeWithText("Rename").performClick()
        rule.onNode(hasSetTextAction()).performTextReplacement("Android")
        capture("rename")
        rule.onNodeWithText("Delete").performClick()
        rule.onNodeWithText("Group").performClick()
        rule.onNodeWithText("Design").performClick()
        rule.onNodeWithTag("groups.confirm").assertIsNotEnabled()
        capture("protected")
        rule.onNodeWithText("Group").performClick()
        rule.onNodeWithText("Design / Mobile").performClick()
        rule.onNodeWithTag("groups.confirm").performClick()
        val confirmation = isDialog() and hasAnyDescendant(hasText("Delete “Design / Mobile”?"))
        capture("confirm", confirmation)
        assertEquals(listOf(null), host.requests)
        host.answer = { host.catalog.copy(revision = "v2", groups = host.catalog.groups - host.mobile,
            projects = listOf(host.app.copy(groupId = null), host.book)) }
        rule.onNode(hasAnyAncestor(confirmation) and hasText("Delete")).performClick()
        rule.onNodeWithText("Project groups updated").assertIsDisplayed()
        assertEquals(listOf(null, ProjectGroupChange.ConfirmDelete("v1", host.mobile.id)), host.requests)
        assertEquals(1, changes)
    }
}
