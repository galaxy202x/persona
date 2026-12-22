package persona.feature.assistant.overview

import android.graphics.Bitmap
import androidx.compose.ui.test.assertIsDisplayed
import androidx.compose.ui.test.junit4.createComposeRule
import androidx.compose.ui.test.onAllNodesWithTag
import androidx.compose.ui.test.onNodeWithTag
import androidx.compose.ui.test.onNodeWithText
import androidx.test.ext.junit.runners.AndroidJUnit4
import java.io.ByteArrayOutputStream
import java.util.concurrent.CopyOnWriteArrayList
import org.junit.Assert.assertEquals
import org.junit.Rule
import org.junit.Test
import org.junit.runner.RunWith
import org.robolectric.annotation.Config
import org.robolectric.annotation.GraphicsMode
import persona.core.contracts.DecisionVisualEvidence
import persona.core.contracts.DecisionVisualMetric
import persona.core.contracts.DecisionVisualScreenshot
import persona.core.contracts.Todo
import persona.core.contracts.TodoAsk
import persona.core.contracts.TodoDue
import persona.core.contracts.TodoImageUpload
import persona.core.contracts.generated.TodoDecisionOption
import persona.core.designsystem.PersonaTheme
import persona.core.domain.tasks.OverviewDecisionItem
import persona.core.domain.tasks.TodoImagesSource

@RunWith(AndroidJUnit4::class)
@Config(sdk = [35], qualifiers = "en-w360dp-h800dp-xhdpi")
@GraphicsMode(GraphicsMode.Mode.NATIVE)
class OverviewVisualEvidenceUiTest {
    @get:Rule val rule = createComposeRule()

    @Test fun overviewDecisionCardRendersVisualEvidenceWhenPresent() {
        val png = tinyPngBytes()
        val requested = CopyOnWriteArrayList<Triple<String, String, String?>>()
        val fakeImages = object : TodoImagesSource {
            override suspend fun todoImageBytes(todoId: String, imageId: String, manager: String?): ByteArray {
                requested += Triple(todoId, imageId, manager)
                return png
            }

            override suspend fun createTodoWithImages(
                title: String,
                notes: String,
                due: TodoDue?,
                images: List<TodoImageUpload>,
                operationId: String?,
            ): Todo = error("unused")
        }

        val todo = Todo(
            id = "todo-vis-1",
            title = "Approve home hero update",
            manager = "work",
            ask = TodoAsk(
                outcome = "decide",
                verdict = "Approve the updated hero?",
                askedAt = "2026-12-22T09:00:00Z",
                options = listOf(TodoDecisionOption(label = "Approve")),
                visualEvidence = DecisionVisualEvidence(
                    screenshots = listOf(
                        DecisionVisualScreenshot(
                            label = "New hero",
                            imageUrl = "/api/v1/todos/todo-vis-1/images/decision-2026-12-22T09:00:00Z-0",
                        ),
                    ),
                    metrics = listOf(
                        DecisionVisualMetric(
                            metric = "CLS",
                            before = "0.18",
                            after = "0.01",
                            delta = "-0.17",
                            status = "improved",
                        ),
                    ),
                ),
            ),
        )
        val item = OverviewDecisionItem(
            todo = todo,
            directionName = "Homepage",
            detail = "Approve the updated hero?",
            options = todo.ask!!.options!!,
            recommend = "Approve",
            canQuickPick = true,
            askedAt = "2026-12-22T09:00:00Z",
            waitingSinceMs = 1L,
        )

        rule.setContent {
            PersonaTheme(darkTheme = false, reduceMotion = true) {
                OverviewDecisionCard(
                    decision = item,
                    onOpenTodo = {},
                    onSubmitOption = null,
                    todoImages = fakeImages,
                )
            }
        }

        rule.waitUntil(timeoutMillis = 5_000) {
            rule.onAllNodesWithTag("overview-decision-visual-evidence-todo-vis-1-thumb-0").fetchSemanticsNodes().isNotEmpty()
        }
        rule.onNodeWithTag("overview-decision-visual-evidence-todo-vis-1").assertIsDisplayed()
        rule.onNodeWithTag("overview-decision-visual-evidence-todo-vis-1-thumb-0").assertIsDisplayed()
        rule.onNodeWithText("New hero").assertIsDisplayed()
        rule.onNodeWithText("CLS").assertIsDisplayed()
        assertEquals(
            listOf(Triple("todo-vis-1", "decision-2026-12-22T09:00:00Z-0", "work")),
            requested,
        )
    }

    @Test fun overviewDecisionCardOmitsVisualEvidenceWhenAbsent() {
        val todo = Todo(
            id = "todo-vis-2",
            title = "Plain decision",
            ask = TodoAsk(
                outcome = "decide",
                verdict = "Continue?",
                askedAt = "2026-12-22T09:00:00Z",
                options = listOf(TodoDecisionOption(label = "Yes")),
            ),
        )
        val item = OverviewDecisionItem(
            todo = todo,
            directionName = null,
            detail = "Continue?",
            options = todo.ask!!.options!!,
            recommend = "Yes",
            canQuickPick = true,
            askedAt = "2026-12-22T09:00:00Z",
            waitingSinceMs = 1L,
        )

        rule.setContent {
            PersonaTheme(darkTheme = false, reduceMotion = true) {
                OverviewDecisionCard(
                    decision = item,
                    onOpenTodo = {},
                    onSubmitOption = null,
                )
            }
        }

        rule.onNodeWithTag("overview-decision-visual-evidence-todo-vis-2").assertDoesNotExist()
    }

    private fun tinyPngBytes(): ByteArray {
        val bmp = Bitmap.createBitmap(4, 4, Bitmap.Config.ARGB_8888)
        val out = ByteArrayOutputStream()
        bmp.compress(Bitmap.CompressFormat.PNG, 100, out)
        return out.toByteArray()
    }
}
