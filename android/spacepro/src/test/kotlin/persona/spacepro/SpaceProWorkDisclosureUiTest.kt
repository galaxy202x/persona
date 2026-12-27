package persona.spacepro

import android.content.ComponentName
import androidx.activity.ComponentActivity
import androidx.compose.runtime.CompositionLocalProvider
import androidx.compose.runtime.getValue
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.remember
import androidx.compose.runtime.setValue
import androidx.compose.ui.test.assertIsDisplayed
import androidx.compose.ui.test.junit4.createComposeRule
import androidx.compose.ui.test.onNodeWithText
import androidx.compose.ui.test.performClick
import androidx.compose.ui.unit.dp
import org.junit.Assert.assertEquals
import org.junit.Rule
import org.junit.Test
import org.junit.runner.RunWith
import org.robolectric.RobolectricTestRunner
import org.robolectric.RuntimeEnvironment
import org.robolectric.Shadows
import org.robolectric.annotation.Config
import org.robolectric.annotation.GraphicsMode
import persona.core.contracts.Fold
import persona.core.contracts.Item
import persona.spacepro.state.SpatialWorkPage
import persona.spacepro.state.TranscriptRow
import persona.spacepro.state.projectTranscriptRows
import persona.spacepro.state.spatialWorkStep
import persona.spacepro.ui.LocalSpatialReduceMotion
import persona.spacepro.ui.SpatialWorkDetails
import persona.spacepro.ui.workReplyPreviews

@RunWith(RobolectricTestRunner::class)
@Config(sdk = [35], qualifiers = "en-w480dp-h640dp-xhdpi", application = android.app.Application::class)
@GraphicsMode(GraphicsMode.Mode.NATIVE)
class SpaceProWorkDisclosureUiTest {
    init {
        val app = RuntimeEnvironment.getApplication()
        Shadows.shadowOf(app.packageManager).addActivityIfNotPresent(ComponentName(app, ComponentActivity::class.java))
    }

    @get:Rule val rule = createComposeRule()

    @Test
    fun openingLiveWorkMovesTheLatestUpdateInsideExactlyOnce() {
        val update = Item("update", 3, role = "assistant", kind = "text", narration = true, text = "Checking dates")
        val call = Item("action", 4, role = "assistant", kind = "tool_use", toolName = "Calendar")
        val rows = projectTranscriptRows(listOf(update, call), emptyList())
        val row = rows.single() as TranscriptRow.ToolGroupRow
        rule.setContent {
            var open by remember { mutableStateOf(false) }
            CompositionLocalProvider(LocalSpatialReduceMotion provides true) {
                SpatialWorkDetails(
                    row = row, expanded = open, running = true, maxHeight = 300.dp, history = null,
                    replyPreview = workReplyPreviews(rows)[row.stableId], onToggle = { open = !open },
                    read = { error("A live step is already present") }, image = {},
                )
            }
        }
        val header = rule.onNodeWithText("Working · 2 steps")
        val preview = rule.onNodeWithText("Checking dates")
        preview.assertIsDisplayed()
        rule.onNodeWithText("Update").assertDoesNotExist()
        header.performClick()
        rule.onNodeWithText("Update").assertIsDisplayed()
        preview.assertIsDisplayed()
        header.performClick()
        rule.onNodeWithText("Update").assertDoesNotExist()
        preview.assertIsDisplayed()
    }

    @Test
    fun disclosureReadsOnlyOnExplicitOpenRetriesInPlaceAndCanBeCollapsedAgain() {
        val fold = Item("fold:lookup", 2, kind = "fold", fold = Fold(items = 1, tools = 1, throughSeq = 2, throughId = "lookup"))
        val row = projectTranscriptRows(listOf(fold), emptyList()).single() as TranscriptRow.ToolGroupRow
        val result = Item("lookup", 2, kind = "tool_result", text = "Saved three dates")
        var reads = 0
        rule.setContent {
            var open by remember { mutableStateOf(false) }
            CompositionLocalProvider(LocalSpatialReduceMotion provides true) {
                SpatialWorkDetails(
                    row = row, expanded = open, running = false, maxHeight = 300.dp, history = "edition",
                    onToggle = { open = !open },
                    read = { request ->
                        assertEquals(fold, request.anchor)
                        reads++
                        if (reads == 1) null else SpatialWorkPage(listOf(checkNotNull(result.spatialWorkStep())))
                    },
                    image = {},
                )
            }
        }
        val header = rule.onNodeWithText("1 step")
        header.assertIsDisplayed()
        assertEquals(0, reads)
        header.performClick()
        rule.onNodeWithText("Retry").assertIsDisplayed().performClick()
        rule.onNodeWithText("Saved three dates").assertIsDisplayed()
        assertEquals(2, reads)
        header.performClick()
        rule.onNodeWithText("Saved three dates").assertDoesNotExist()
        header.assertIsDisplayed()
        assertEquals(2, reads)
    }
}
