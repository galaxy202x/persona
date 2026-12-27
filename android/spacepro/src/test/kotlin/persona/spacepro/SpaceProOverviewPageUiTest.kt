package persona.spacepro

import android.content.ComponentName
import androidx.activity.ComponentActivity
import androidx.compose.runtime.mutableStateOf
import androidx.compose.ui.test.assertIsDisplayed
import androidx.compose.ui.test.hasSetTextAction
import androidx.compose.ui.test.junit4.createComposeRule
import androidx.compose.ui.test.onNodeWithText
import androidx.compose.ui.test.performClick
import androidx.compose.ui.test.performTextInput
import java.time.Instant
import java.time.LocalDate
import java.time.ZoneId
import org.junit.Assert.assertEquals
import org.junit.Rule
import org.junit.Test
import org.junit.runner.RunWith
import org.robolectric.RobolectricTestRunner
import org.robolectric.RuntimeEnvironment
import org.robolectric.Shadows
import org.robolectric.annotation.Config
import org.robolectric.annotation.GraphicsMode
import persona.core.contracts.Interaction
import persona.core.contracts.Session
import persona.core.contracts.Todo
import persona.spacepro.state.HubWebDestination
import persona.spacepro.state.SpatialOverview
import persona.spacepro.state.SpatialUiState
import persona.spacepro.state.WorkspaceMode
import persona.spacepro.ui.OverviewActions
import persona.spacepro.ui.OverviewBody
import persona.spacepro.ui.SpatialTodosWorkbench

@RunWith(RobolectricTestRunner::class)
@Config(sdk = [35], qualifiers = "en-w1200dp-h840dp-mdpi", application = android.app.Application::class)
@GraphicsMode(GraphicsMode.Mode.NATIVE)
class SpaceProOverviewPageUiTest {
    init {
        val app = RuntimeEnvironment.getApplication()
        Shadows.shadowOf(app.packageManager).addActivityIfNotPresent(ComponentName(app, ComponentActivity::class.java))
    }

    @get:Rule val rule = createComposeRule()

    @Test fun aVisibleRequestAndWorkItemOpenTheirOwnDestination() {
        val now = Instant.parse("2026-12-20T08:00:00Z")
        val zone = ZoneId.of("UTC")
        val selected = mutableListOf<String>()
        val request = Interaction(id = "review", sessionId = "a", kind = "plan", sessionTitle = "Choose a hotel")
        val second = request.copy(id = "next", sessionId = "b", kind = "question", sessionTitle = "Confirm dates")
        val agent = Session("computer", "work", state = "working", title = "Updating the map")
        val state = SpatialUiState(
            workspaceMode = WorkspaceMode.Demo, activeWebDestination = HubWebDestination.Overview,
            sessions = listOf(agent), pendingInteractions = listOf(request, second),
        )
        val page = SpatialOverview.from(state, now, zone)
        val actions = OverviewActions(
            navigate = { target, _ -> selected += target.name },
            openToday = { selected += "today" },
            agent = { selected += it.sessionId },
            review = { selected += it.id },
            refresh = {},
        )
        rule.setContent { OverviewBody(page, state, true, now, zone, actions) }
        rule.onNodeWithText("Good morning").assertIsDisplayed()
        rule.onNodeWithText("Confirm dates").assertIsDisplayed().performClick()
        rule.onNodeWithText("Updating the map").assertIsDisplayed().performClick()
        rule.onNodeWithText("Computers").assertIsDisplayed().performClick()
        rule.onNodeWithText("Knowledge").assertIsDisplayed().performClick()
        rule.onNodeWithText("Today’s tasks").assertIsDisplayed().performClick()
        assertEquals(listOf("next", "work", "Machines", "Knowledge", "today"), selected)
    }

    @Test fun todaysListMatchesTheTileAndQuickCreationRevealsTheNewTask() {
        val today = LocalDate.now()
        val tasks = mutableStateOf(listOf(
            Todo("one", title = "Pack a bag", dueDate = today.toString()),
            Todo("two", title = "Return the keys", dueDate = today.plusDays(1).toString()),
        ))
        rule.setContent {
            SpatialTodosWorkbench(
                todos = tasks.value, sessions = emptyList(), secondOpinions = emptyMap(),
                mutatingIds = emptySet(), creating = false, badge = "2", loading = false,
                canOpenWeb = false, focusToday = true, onRefresh = {}, onOpenWebView = {},
                onCreateTodo = { tasks.value += Todo("three", title = it) },
                onToggleDone = { _, _ -> }, onRetryTodo = {}, onOpenAgentSession = {},
                onAnswerTodoAsk = { _, _, _ -> }, onStartTodoPlan = { _, _ -> },
                onDismissTodoPlan = { _, _ -> }, onAcceptTodoDelivery = { _, _ -> },
                onRequestSecondOpinion = { _, _ -> },
            )
        }
        rule.onNodeWithText("1").assertIsDisplayed()
        rule.onNodeWithText("Pack a bag").assertIsDisplayed()
        rule.onNodeWithText("Return the keys").assertDoesNotExist()
        rule.onNode(hasSetTextAction()).performTextInput("Call the hotel")
        rule.onNodeWithText("Add").performClick()
        rule.onNodeWithText("Return the keys").assertExists()
        rule.onNodeWithText("Call the hotel").assertIsDisplayed()
    }
}
