package persona.spacepro

import android.content.ComponentName
import androidx.activity.ComponentActivity
import androidx.compose.runtime.getValue
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.setValue
import androidx.compose.ui.test.assertIsDisplayed
import androidx.compose.ui.test.assertIsNotSelected
import androidx.compose.ui.test.assertIsSelected
import androidx.compose.ui.test.junit4.createComposeRule
import androidx.compose.ui.test.onNodeWithText
import androidx.compose.ui.test.performClick
import org.junit.Rule
import org.junit.Test
import org.junit.runner.RunWith
import org.robolectric.RobolectricTestRunner
import org.robolectric.RuntimeEnvironment
import org.robolectric.Shadows
import org.robolectric.annotation.Config
import org.robolectric.annotation.GraphicsMode
import persona.core.contracts.Interaction
import persona.core.contracts.Question
import persona.core.contracts.QuestionOption
import persona.core.domain.tasks.SessionReviewPresentation
import persona.spacepro.state.SpatialUiState
import persona.spacepro.ui.PendingApprovalList
import persona.spacepro.ui.rememberSpatialAnswerDrafts

@RunWith(RobolectricTestRunner::class)
@Config(sdk = [35], qualifiers = "en-w420dp-h380dp-xhdpi", application = android.app.Application::class)
@GraphicsMode(GraphicsMode.Mode.NATIVE)
class SpaceProReviewFocusUiTest {
    init {
        val app = RuntimeEnvironment.getApplication()
        Shadows.shadowOf(app.packageManager).addActivityIfNotPresent(ComponentName(app, ComponentActivity::class.java))
    }

    @get:Rule val rule = createComposeRule()

    private val day = Interaction(
        "day", "laptop", "travel", kind = "question",
        questions = listOf(Question("Pick a day", options = listOf(QuestionOption("Tuesday"), QuestionOption("Friday")))),
    )
    private val city = Interaction(
        "city", "desktop", "meeting", kind = "question",
        questions = listOf(Question("Pick a city", options = listOf(QuestionOption("Rome"), QuestionOption("Paris")))),
    )

    @Test fun movingToTheNextRequestAndReturningKeepsTheOriginalUnsentChoice() {
        var live by mutableStateOf(SpatialUiState(pendingInteractions = listOf(day, city)))
        var focus by mutableStateOf(day)
        var displayed by mutableStateOf(true)
        rule.setContent {
            val drafts = rememberSpatialAnswerDrafts(live)
            if (displayed) {
                PendingApprovalList(
                    state = live, drafts = drafts,
                    interactions = live.actionableInteractions.sortedByDescending { it.id == focus.id },
                    focusedOccurrence = SessionReviewPresentation.occurrenceKey(focus),
                    onMarkPlanRead = {}, onResolve = { _, _, _ -> error("Choosing an option must not send it") },
                )
            }
        }
        val tuesday = rule.onNodeWithText("Tuesday")
        tuesday.assertIsDisplayed().performClick().assertIsSelected()
        rule.runOnIdle { focus = city }
        rule.onNodeWithText("Rome").assertIsDisplayed().performClick().assertIsSelected()
        rule.runOnIdle { displayed = false }
        rule.waitForIdle()
        rule.runOnIdle {
            focus = day
            displayed = true
        }
        tuesday.assertIsDisplayed().assertIsSelected()
        rule.runOnIdle {
            focus = day.copy(createdAt = "2026-12-23T11:00:00Z")
            live = live.copy(pendingInteractions = listOf(focus, city))
        }
        tuesday.assertIsDisplayed().assertIsNotSelected()
    }
}
