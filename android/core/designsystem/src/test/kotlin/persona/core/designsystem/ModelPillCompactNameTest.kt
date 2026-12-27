package persona.core.designsystem

import android.graphics.Bitmap
import androidx.compose.foundation.background
import androidx.compose.foundation.layout.Arrangement
import androidx.compose.foundation.layout.Box
import androidx.compose.foundation.layout.Column
import androidx.compose.foundation.layout.width
import androidx.compose.runtime.getValue
import androidx.compose.runtime.setValue
import androidx.compose.ui.Modifier
import androidx.compose.ui.graphics.asAndroidBitmap
import androidx.compose.ui.platform.testTag
import androidx.compose.ui.semantics.SemanticsProperties
import androidx.compose.ui.semantics.getOrNull
import androidx.compose.ui.test.assertContentDescriptionContains
import androidx.compose.ui.test.captureToImage
import androidx.compose.ui.test.junit4.createComposeRule
import androidx.compose.ui.test.onNodeWithTag
import androidx.compose.ui.unit.dp
import androidx.test.ext.junit.runners.AndroidJUnit4
import org.junit.Assert.assertEquals
import org.junit.Rule
import org.junit.Test
import org.junit.runner.RunWith
import org.robolectric.annotation.Config
import org.robolectric.annotation.GraphicsMode
import java.io.File

/**
 * Adaptive model display name inside [JModelPill]: switches to [persona.core.contracts.ModelNames.compactDisplay]
 * only when the full name overflows the measured slot width, preserves full names when space suffices, and keeps
 * thinking effort, icons, and full accessibility [spoken] descriptions unchanged.
 */
@RunWith(AndroidJUnit4::class)
@Config(sdk = [35], qualifiers = "en-w360dp-h780dp-xhdpi")
class ModelPillCompactNameTest {
    @get:Rule val rule = createComposeRule()

    private fun renderedModelName(tag: String = "model-pill-name"): String =
        rule.onNodeWithTag(tag, useUnmergedTree = true).fetchSemanticsNode()
            .config.getOrNull(SemanticsProperties.Text)
            .orEmpty()
            .joinToString("") { it.text }

    @GraphicsMode(GraphicsMode.Mode.NATIVE)
    @Test fun switchesToCompactNameWhenFullNameOverflowsAndKeepsFullSpokenLabel() {
        val spoken = "Select model. Current: Gemini 4 Neon, thinking effort: High"
        rule.setContent {
            PersonaTheme(darkTheme = false, reduceMotion = true, style = AppStyle.Glass) {
                Box(Modifier.width(120.dp)) {
                    JModelPill(
                        content = ModelPillContent(provider = "agy", model = "Gemini 4 Neon", effort = "High"),
                        spoken = spoken,
                        onClick = {},
                        modifier = Modifier.testTag("pill"),
                        width = ModelPillWidth.AgentComposer,
                    )
                }
            }
        }
        assertEquals("Neon", renderedModelName())
        rule.onNodeWithTag("pill").assertContentDescriptionContains("Gemini 4 Neon", substring = true)
        rule.onNodeWithTag("pill").assertContentDescriptionContains("High", substring = true)
    }

    @GraphicsMode(GraphicsMode.Mode.NATIVE)
    @Test fun keepsFullModelNameWhenEnoughWidthIsAvailable() {
        val spoken = "Select model. Current: Gemini 4 Neon, thinking effort: High"
        rule.setContent {
            PersonaTheme(darkTheme = false, reduceMotion = true, style = AppStyle.Glass) {
                Box(Modifier.width(300.dp)) {
                    JModelPill(
                        content = ModelPillContent(provider = "agy", model = "Gemini 4 Neon", effort = "High"),
                        spoken = spoken,
                        onClick = {},
                        modifier = Modifier.testTag("pill"),
                        width = ModelPillWidth.Wide,
                    )
                }
            }
        }
        assertEquals("Gemini 4 Neon", renderedModelName())
        rule.onNodeWithTag("pill").assertContentDescriptionContains("Gemini 4 Neon", substring = true)
    }

    @GraphicsMode(GraphicsMode.Mode.NATIVE)
    @Test fun preservesVersionInCompactGptAndGeminiFlashNames() {
        rule.setContent {
            PersonaTheme(darkTheme = false, reduceMotion = true, style = AppStyle.Glass) {
                Column(verticalArrangement = Arrangement.spacedBy(Tokens.Space.xs)) {
                    Box(Modifier.width(120.dp)) {
                        JModelPill(
                            content = ModelPillContent(provider = "codex", model = "GPT-6.2 Sol", effort = "High"),
                            spoken = "Select model. Current: GPT-6.2 Sol, thinking effort: High",
                            onClick = {},
                            modifier = Modifier.testTag("pill-gpt"),
                            width = ModelPillWidth.AgentComposer,
                        )
                    }
                    Box(Modifier.width(120.dp)) {
                        JModelPill(
                            content = ModelPillContent(provider = "agy", model = "Gemini 3.8 Flash", effort = "High"),
                            spoken = "Select model. Current: Gemini 3.8 Flash, thinking effort: High",
                            onClick = {},
                            modifier = Modifier.testTag("pill-flash"),
                            width = ModelPillWidth.AgentComposer,
                        )
                    }
                }
            }
        }
        val names = rule.onAllNodes(androidx.compose.ui.test.hasTestTag("model-pill-name"), useUnmergedTree = true)
            .fetchSemanticsNodes()
            .map { node -> node.config.getOrNull(SemanticsProperties.Text).orEmpty().joinToString("") { it.text } }
        assertEquals(listOf("6.2 Sol", "3.8 Flash"), names)
    }

    @GraphicsMode(GraphicsMode.Mode.NATIVE)
    @Test fun fallsBackToEllipsisWhenCompactNameStillOverflows() {
        val spoken = "Select model. Current: Gemini 3.8 Flash Lite, thinking effort: High"
        rule.setContent {
            PersonaTheme(darkTheme = false, reduceMotion = true, style = AppStyle.Glass) {
                Box(Modifier.width(96.dp)) {
                    JModelPill(
                        content = ModelPillContent(provider = "agy", model = "Gemini 3.8 Flash Lite", effort = "High"),
                        spoken = spoken,
                        onClick = {},
                        modifier = Modifier.testTag("pill-tight"),
                        width = ModelPillWidth.AgentComposer,
                    )
                }
            }
        }
        assertEquals("3.8 Flash Lite", renderedModelName())
        rule.onNodeWithTag("pill-tight").assertContentDescriptionContains("Gemini 3.8 Flash Lite", substring = true)
    }

    @GraphicsMode(GraphicsMode.Mode.NATIVE)
    @Test fun rendersLightAndDarkCompactVsFullComparisonShots() {
        val outDir = File(System.getProperty("persona.shots")?.takeIf(String::isNotBlank) ?: "build/model-pill-compact-shots")
        outDir.mkdirs()
        var darkTheme by androidx.compose.runtime.mutableStateOf(false)
        rule.setContent {
            PersonaTheme(darkTheme = darkTheme, reduceMotion = true, style = AppStyle.Glass) {
                Column(
                    Modifier.background(PersonaTheme.palette.background).width(320.dp).testTag("shot"),
                    verticalArrangement = Arrangement.spacedBy(Tokens.Space.m),
                ) {
                    Box(Modifier.width(120.dp)) {
                        JModelPill(
                            content = ModelPillContent(provider = "agy", model = "Gemini 4 Neon", effort = "High"),
                            spoken = "Select model. Current: Gemini 4 Neon, thinking effort: High",
                            onClick = {},
                            width = ModelPillWidth.AgentComposer,
                        )
                    }
                    Box(Modifier.width(300.dp)) {
                        JModelPill(
                            content = ModelPillContent(provider = "agy", model = "Gemini 4 Neon", effort = "High"),
                            spoken = "Select model. Current: Gemini 4 Neon, thinking effort: High",
                            onClick = {},
                            width = ModelPillWidth.Wide,
                        )
                    }
                    Box(Modifier.width(120.dp)) {
                        JModelPill(
                            content = ModelPillContent(provider = "codex", model = "GPT-6.2 Sol", effort = "High"),
                            spoken = "Select model. Current: GPT-6.2 Sol, thinking effort: High",
                            onClick = {},
                            width = ModelPillWidth.AgentComposer,
                        )
                    }
                }
            }
        }
        for (dark in listOf(false, true)) {
            rule.runOnIdle { darkTheme = dark }
            rule.waitForIdle()
            val tag = if (dark) "dark" else "light"
            val bitmap = rule.onNodeWithTag("shot").captureToImage().asAndroidBitmap()
            File(outDir, "model-pill-compact-$tag.png").outputStream().use {
                bitmap.compress(Bitmap.CompressFormat.PNG, 100, it)
            }
        }
    }
}
