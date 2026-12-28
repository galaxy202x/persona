package persona.feature.assistant.overview

import android.graphics.Bitmap
import androidx.compose.foundation.background
import androidx.compose.foundation.layout.Box
import androidx.compose.foundation.layout.fillMaxSize
import androidx.compose.runtime.*
import androidx.compose.ui.Modifier
import androidx.compose.ui.graphics.asAndroidBitmap
import androidx.compose.ui.platform.LocalDensity
import androidx.compose.ui.test.*
import androidx.compose.ui.test.junit4.createComposeRule
import androidx.compose.ui.unit.Density
import androidx.test.ext.junit.runners.AndroidJUnit4
import java.io.File
import java.time.ZonedDateTime
import org.junit.Assert.assertEquals
import org.junit.Rule
import org.junit.Test
import org.junit.runner.RunWith
import org.robolectric.annotation.Config
import org.robolectric.annotation.GraphicsMode
import persona.core.contracts.Session
import persona.core.contracts.api.KnowledgeOverview
import persona.core.contracts.api.UsageDay
import persona.core.designsystem.*
import persona.core.domain.tasks.OverviewActiveItem
import persona.core.domain.tasks.OverviewSnapshot
import persona.core.domain.tasks.OverviewUnreadItem

@RunWith(AndroidJUnit4::class)
@Config(sdk = [35], qualifiers = "zh-rCN-w400dp-h860dp-xhdpi")
@GraphicsMode(GraphicsMode.Mode.NATIVE)
class OverviewMorningTest {
    @get:Rule val rule = createComposeRule()

    @Test fun morning() = render(false)

    @Test
    @Config(sdk = [35], qualifiers = "en-w320dp-h860dp-xhdpi")
    fun narrowLargeText() = render(true)

    private fun render(large: Boolean) {
        val now = ZonedDateTime.parse("2026-12-22T09:12:00Z")
        val snapshot = OverviewSnapshot(
            unread = listOf(OverviewUnreadItem.Agent(Session("desk", "first", title = "Travel checklist", state = "unread"), "Studio", 0, 0L)),
            active = listOf(OverviewActiveItem.Agent(Session("desk", "second", title = "Prepare a weekly summary", state = "working"), "Studio", 0L)),
        )
        val morning = OverviewMorning(
            ComputerSummary(2, 2, 34.0, 62.0, null),
            listOf(10L, 16L, 8L, 22L, 19L, 34L, 26L).map { UsageDay(input = it * 100_000L) },
            KnowledgeOverview(1256, 322, 48, 0), true,
            listOf(
                AgendaItem(AgendaKind.Meeting, "daily", "Design review", now.plusMinutes(18).toInstant(), now.plusMinutes(48).toInstant()),
                AgendaItem(AgendaKind.Personal, "todo", "Pick up groceries", now.plusHours(3).toInstant()),
                AgendaItem(AgendaKind.Routine, "task", "Evening briefing", now.plusHours(9).toInstant()),
            ),
        )
        var picked = ""
        val actions = OverviewActions(onOpenComputers = { picked = "computers" }, onOpenTokens = { picked = "tokens" },
            onOpenCalendar = { picked = "calendar" }, onOpenKnowledge = { picked = "knowledge" },
            onOpenPersonalTodo = { picked = it }, onOpenSchedule = { picked = "schedule" }, onOpenMainChat = { picked = "chat" })
        var dark by mutableStateOf(false)
        var style by mutableStateOf(AppStyle.Glass)
        rule.setContent {
            val density = LocalDensity.current
            CompositionLocalProvider(LocalDensity provides if (large) Density(density.density, 2f) else density) {
                PersonaTheme(darkTheme = dark, style = style, reduceMotion = true) {
                    Box(Modifier.fillMaxSize().background(PersonaTheme.palette.background)) {
                        OverviewScreen(snapshot, emptyList(), emptyList(), null, actions, now = now, onBack = {}, morning = morning)
                    }
                }
            }
        }
        for (theme in AppStyle.entries) for (night in listOf(false, true)) {
            rule.runOnIdle { dark = night; style = theme }
            rule.waitForIdle()
            rule.onNodeWithTag("overview-greeting-header").assertIsDisplayed()
            val dir = File(if (large) "build/morning-large" else "build/morning").apply { mkdirs() }
            File(dir, "overview-$theme-$night.png").outputStream().use {
                rule.onRoot().captureToImage().asAndroidBitmap().compress(Bitmap.CompressFormat.PNG, 100, it)
            }
        }
        for (name in listOf("Computers", "Tokens", "Knowledge", "Calendar")) {
            rule.onNodeWithTag("overview-tile-$name").performScrollTo().performClick()
            assertEquals(name.lowercase(), picked)
        }
        rule.onNodeWithTag("agenda:Meeting:daily").performScrollTo().performClick()
        assertEquals("chat", picked)
        rule.onNodeWithTag("agenda:Personal:todo").performScrollTo().performClick()
        assertEquals("todo", picked)
        rule.onNode(hasScrollToIndexAction()).performScrollToNode(hasTestTag("agenda:Routine:task"))
        rule.onNodeWithTag("agenda:Routine:task").performClick()
        assertEquals("schedule", picked)
        if (large) {
            val dir = File("build/morning-large")
            File(dir, "agenda.png").outputStream().use {
                rule.onRoot().captureToImage().asAndroidBitmap().compress(Bitmap.CompressFormat.PNG, 100, it)
            }
        }
    }
}
