package persona.feature.assistant.overview

import androidx.compose.ui.test.assertIsDisplayed
import androidx.compose.ui.test.assertTextContains
import androidx.compose.ui.test.junit4.createComposeRule
import androidx.compose.ui.test.onNodeWithTag
import androidx.compose.ui.test.onNodeWithText
import androidx.compose.ui.test.performClick
import androidx.test.ext.junit.runners.AndroidJUnit4
import org.junit.Assert.assertEquals
import org.junit.Rule
import org.junit.Test
import org.junit.runner.RunWith
import org.robolectric.annotation.Config
import persona.core.contracts.SessionKey
import persona.core.contracts.Todo
import persona.core.contracts.TodoAsk
import persona.core.contracts.generated.MachineID
import persona.core.contracts.generated.SessionID
import persona.core.contracts.generated.TodoDecisionOption
import persona.core.contracts.generated.TodoDecisionTerminal
import persona.core.designsystem.PersonaTheme
import persona.core.domain.tasks.OverviewDecisionItem

@RunWith(AndroidJUnit4::class)
@Config(sdk = [35], qualifiers = "en-w360dp-h800dp-xhdpi")
class OverviewBlockedRoundUiTest {
    @get:Rule val rule = createComposeRule()

    @Test fun overviewDecisionCardBlockedRoundHidesQuickPickOptionsAndSupportsResendTerminalAndDecline() {
        val chosen = "**Ryokan** `Hanami`"
        val todo = Todo(
            id = "todo-ov-1",
            title = "Book Kyoto ryokan",
            ask = TodoAsk(
                outcome = "decide",
                verdict = "Which ryokan?",
                askedAt = "2026-12-10T09:00:00Z",
                recommend = chosen,
                options = listOf(
                    TodoDecisionOption(label = chosen),
                    TodoDecisionOption(label = "Kaede"),
                ),
                delivery = "blocked",
                chosen = chosen,
                resumeTerminal = TodoDecisionTerminal(MachineID("m-ov"), SessionID("s-ov")),
            ),
        )
        val item = OverviewDecisionItem(
            todo = todo,
            directionName = "Kyoto trip",
            detail = "Which ryokan?",
            options = todo.ask!!.options!!,
            recommend = chosen,
            canQuickPick = true,
            askedAt = "2026-12-10T09:00:00Z",
            waitingSinceMs = 1L,
        )
        val resent = mutableListOf<String>()
        var openedTerminal: SessionKey? = null
        var declinedCount = 0

        rule.setContent {
            PersonaTheme {
                OverviewDecisionCard(
                    decision = item,
                    onOpenTodo = {},
                    onSubmitOption = { _, option, onDone, _ ->
                        resent += option
                        onDone(OverviewDecisionAnswerResult.Pending)
                    },
                    onDeclineBlocked = { _, onDone, _ ->
                        declinedCount++
                        onDone(OverviewDecisionAnswerResult.RecordedForSupervisor)
                    },
                    onOpenTerminal = { openedTerminal = it },
                )
            }
        }
        rule.waitForIdle()

        rule.onNodeWithTag("overview-decision-blocked-todo-ov-1-chosen").assertIsDisplayed().assertTextContains(chosen, substring = true)
        rule.onNodeWithTag("overview-decision-opt-todo-ov-1-Kaede").assertDoesNotExist()

        rule.onNodeWithTag("overview-decision-blocked-todo-ov-1-open-terminal").assertIsDisplayed().performClick()
        assertEquals(SessionKey("m-ov", "s-ov"), openedTerminal)

        rule.onNodeWithTag("overview-decision-blocked-todo-ov-1-send-again").assertIsDisplayed().performClick()
        rule.waitForIdle()
        assertEquals(listOf(chosen), resent)
        rule.onNodeWithText("Delivering it to the Agent", substring = true).assertIsDisplayed()
        assertEquals(0, declinedCount)
    }
}
