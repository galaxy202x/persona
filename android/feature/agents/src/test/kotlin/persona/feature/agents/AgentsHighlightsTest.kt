package persona.feature.agents

import android.graphics.Bitmap
import android.graphics.Canvas
import androidx.compose.foundation.background
import androidx.compose.foundation.layout.Box
import androidx.compose.foundation.layout.fillMaxSize
import androidx.compose.runtime.*
import androidx.compose.ui.Modifier
import androidx.compose.ui.graphics.asAndroidBitmap
import androidx.compose.ui.platform.testTag
import androidx.compose.ui.test.*
import androidx.compose.ui.test.junit4.createComposeRule
import androidx.test.ext.junit.runners.AndroidJUnit4
import java.io.File
import org.junit.Assert.assertEquals
import org.junit.Rule
import org.junit.Test
import org.junit.runner.RunWith
import org.robolectric.annotation.Config
import org.robolectric.annotation.GraphicsMode
import persona.core.contracts.Machine
import persona.core.contracts.Session
import persona.core.contracts.api.HighlightReason
import persona.core.contracts.api.HighlightRow
import persona.core.contracts.api.HighlightSection
import persona.core.contracts.api.HighlightTier
import persona.core.designsystem.*

@RunWith(AndroidJUnit4::class)
@Config(sdk = [35], qualifiers = "zh-rCN-w400dp-h860dp-xhdpi")
@GraphicsMode(GraphicsMode.Mode.NATIVE)
class AgentsHighlightsTest {
    @get:Rule val rule = createComposeRule()

    @Test fun olderHubRestoresOrdinaryGrouping() {
        val model = agentsModel(listOf(Session("desk", "one", title = "Checklist", state = "working")),
            listOf(Machine("desk", online = true)))
        val missing = AgentHighlightsSource("old", "assistant") { throw UnsupportedOperationException() }
        rule.setContent {
            PersonaTheme(reduceMotion = true) {
                CompositionLocalProvider(LocalHomeChrome provides agentsHomeChrome, LocalAgentHighlights provides missing) {
                    AgentsScreen(model, NoNavigation, AgentsMetadata())
                }
            }
        }
        rule.waitUntil(10_000) { rule.onAllNodesWithTag("agents-grouping").fetchSemanticsNodes().isNotEmpty() }
        rule.onNodeWithTag("agents-grouping").performClick()
        rule.onNodeWithText("推荐").performClick()
        rule.waitUntil(10_000) { rule.onAllNodesWithText("Checklist").fetchSemanticsNodes().isNotEmpty() }
        rule.onNodeWithTag("agents-grouping").performClick()
        rule.waitUntil(10_000) { rule.onAllNodesWithText("推荐").fetchSemanticsNodes().isEmpty() }
        rule.onNodeWithText("按仓库").assertIsDisplayed()
    }

    @Test fun grouping() {
        val sessions = listOf(
            Session("desk", "one", title = "Travel checklist", state = "unread"),
            Session("desk", "two", title = "Prepare a weekly summary", state = "working"),
            Session("desk", "three", title = "Review the itinerary", state = "idle"),
        )
        val model = agentsModel(sessions, listOf(Machine("desk", "Studio", online = true)))
        val extra = Session("desk", "four", title = "Choose a hotel", state = "idle")
        fun row(s: Session, reason: HighlightReason) = HighlightRow(s.key, s, reason)
        val source = AgentHighlightsSource("synthetic", "assistant") {
            listOf(
                HighlightSection(HighlightTier.Focused, false, listOf(
                    row(sessions[1], HighlightReason.Message), row(sessions[0], HighlightReason.Unread),
                )),
                HighlightSection(HighlightTier.Recent, true, listOf(
                    row(sessions[2], HighlightReason.Opened), row(extra, HighlightReason.Opened),
                )),
            )
        }
        var enabled by mutableStateOf(false)
        var dark by mutableStateOf(false)
        var style by mutableStateOf(AppStyle.Glass)
        rule.setContent {
            PersonaTheme(darkTheme = dark, style = style, reduceMotion = true) {
                CompositionLocalProvider(LocalHomeChrome provides agentsHomeChrome,
                    LocalAgentHighlights provides if (enabled) source else null) {
                    Box(Modifier.fillMaxSize().background(PersonaTheme.palette.background).testTag("shot")) {
                        AgentsScreen(model, NoNavigation, AgentsMetadata())
                    }
                }
            }
        }
        rule.waitUntil(10_000) { rule.onAllNodesWithTag("agents-grouping").fetchSemanticsNodes().isNotEmpty() }
        val grouping = rule.onNodeWithTag("agents-grouping")
        grouping.performClick()
        rule.onNodeWithText("推荐").assertDoesNotExist()
        rule.onNodeWithText("按仓库").performClick()
        rule.runOnIdle { enabled = true }
        grouping.performClick()
        for (theme in listOf(AppStyle.Glass)) for (night in listOf(false, true)) {
            rule.runOnIdle { dark = night; style = theme }
            rule.waitForIdle()
            val root = rule.onNodeWithTag("shot")
            val image = root.captureToImage().asAndroidBitmap().copy(Bitmap.Config.ARGB_8888, true)
            val menu = rule.onNode(isPopup())
            val offset = menu.fetchSemanticsNode().positionOnScreen - root.fetchSemanticsNode().positionOnScreen
            Canvas(image).drawBitmap(menu.captureToImage().asAndroidBitmap(), offset.x, offset.y, null)
            val dir = File("build/highlights").apply { mkdirs() }
            File(dir, "grouping-$theme-$night.png").outputStream().use {
                image.compress(Bitmap.CompressFormat.PNG, 100, it)
            }
        }
        rule.onNodeWithText("推荐").performClick()
        rule.waitUntil(10_000) { rule.onAllNodesWithText("正在关注").fetchSemanticsNodes().isNotEmpty() }
        rule.onNodeWithText(extra.title).assertDoesNotExist()
        rule.onNodeWithText("最近看过").performClick()
        rule.onNodeWithText(extra.title).assertIsDisplayed()
        assertEquals(persona.core.domain.sort.AgentGrouping.Repo, model.page.value.preferences.grouping)
        for (theme in AppStyle.entries) for (night in listOf(false, true)) {
            rule.runOnIdle { dark = night; style = theme }
            rule.waitForIdle()
            val dir = File("build/highlights").apply { mkdirs() }
            File(dir, "highlights-$theme-$night.png").outputStream().use {
                rule.onNodeWithTag("shot").captureToImage().asAndroidBitmap().compress(Bitmap.CompressFormat.PNG, 100, it)
            }
        }
        rule.runOnIdle { enabled = false }
        rule.onNodeWithText("正在关注").assertDoesNotExist()
        rule.onNodeWithText(extra.title).assertDoesNotExist()
    }
}
