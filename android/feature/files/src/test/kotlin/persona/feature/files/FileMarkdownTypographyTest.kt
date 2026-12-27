package persona.feature.files

import android.graphics.Bitmap
import androidx.compose.foundation.layout.Box
import androidx.compose.foundation.layout.PaddingValues
import androidx.compose.foundation.layout.height
import androidx.compose.foundation.layout.width
import androidx.compose.ui.Modifier
import androidx.compose.ui.platform.testTag
import androidx.compose.ui.test.getUnclippedBoundsInRoot
import androidx.compose.ui.test.junit4.createComposeRule
import androidx.compose.ui.test.onAllNodesWithContentDescription
import androidx.compose.ui.test.onAllNodesWithText
import androidx.compose.ui.test.onNodeWithContentDescription
import androidx.compose.ui.test.onNodeWithTag
import androidx.compose.ui.test.onNodeWithText
import androidx.compose.ui.unit.dp
import androidx.compose.ui.unit.width
import androidx.test.ext.junit.runners.AndroidJUnit4
import org.junit.Assert.assertTrue
import org.junit.Rule
import org.junit.Test
import org.junit.runner.RunWith
import org.robolectric.annotation.Config
import org.robolectric.annotation.GraphicsMode
import persona.core.designsystem.AppStyle
import persona.core.designsystem.PersonaTheme
import java.io.ByteArrayOutputStream

/** Verifies FileMarkdown wide-screen prose measure and top-heavy heading rhythm (Issue #41211). */
@RunWith(AndroidJUnit4::class)
@GraphicsMode(GraphicsMode.Mode.NATIVE)
@Config(sdk = [35], qualifiers = "en-w1000dp-h1600dp-xhdpi")
class FileMarkdownTypographyTest {
    @get:Rule val rule = createComposeRule()

    @Test fun wideDocumentCapsProseWhileKeepingHeadingRhythmAndFullWidthCode() {
        val prose = "Comfortable document reading measure keeps long README paragraphs around 640 to 680dp on tablets while preserving full-width code blocks and tables."
        val md = """
            # Document Heading

            $prose

            ## Details

            Tightly paired section copy with `inline_symbol`.

            ```kotlin
            val wideSnippet = "A wide code snippet that should span the full available file column on tablets."
            ```
        """.trimIndent()
        rule.setContent {
            PersonaTheme(darkTheme = false, reduceMotion = true, style = AppStyle.Glass) {
                Box(Modifier.testTag("file-md-root").width(900.dp).height(1200.dp)) {
                    FileMarkdown(
                        text = md,
                        base = "",
                        contentPadding = PaddingValues(),
                        onOpenPath = {},
                        loadImage = { null },
                    )
                }
            }
        }
        rule.waitUntil(10_000) {
            rule.onAllNodesWithText(prose, substring = true).fetchSemanticsNodes().isNotEmpty() &&
                rule.onAllNodesWithText("Details", substring = true).fetchSemanticsNodes().isNotEmpty() &&
                rule.onAllNodesWithText("Tightly paired section copy", substring = true).fetchSemanticsNodes().isNotEmpty()
        }
        rule.waitForIdle()

        val root = rule.onNodeWithTag("file-md-root").getUnclippedBoundsInRoot()
        val h1 = rule.onNodeWithText("Document Heading", substring = true).getUnclippedBoundsInRoot()
        val p1 = rule.onNodeWithText(prose, substring = true).getUnclippedBoundsInRoot()
        val h2 = rule.onNodeWithText("Details", substring = true).getUnclippedBoundsInRoot()
        val p2 = rule.onNodeWithText("Tightly paired section copy", substring = true).getUnclippedBoundsInRoot()

        assertTrue("First heading should not add superfluous top gap (was ${(h1.top - root.top).value}dp)",
            (h1.top - root.top).value <= 1f)
        val h2Top = (h2.top - p1.bottom).value
        val h2Bottom = (p2.top - h2.bottom).value
        assertTrue("Heading bottom gap must be positive (was ${h2Bottom}dp)", h2Bottom > 0f)
        assertTrue("Heading top gap (${h2Top}dp) must be >= 2.5x bottom gap (${h2Bottom}dp)",
            h2Top >= h2Bottom * 2.5f)
        assertTrue("Wide file prose (${p1.width}) must stay within 640..680dp", p1.width in 640.dp..680.dp)
    }

    @Test fun imageParagraphsStayFullWidthWhileImageTextAndPlainProseBehave() {
        val imageBytes = widePng()
        val imageProse = "Inline sentence right beside the image that must wrap across the full document column on a wide tablet instead of stopping at the reading measure."
        val md = """
            ![Standalone diagram](diagram.png)

            [![Linked badge](badge.png)](https://example.com)

            $imageProse ![Inline diagram](inline.png)
        """.trimIndent()
        rule.setContent {
            PersonaTheme(darkTheme = false, reduceMotion = true, style = AppStyle.Glass) {
                Box(Modifier.testTag("file-md-image-root").width(900.dp).height(1400.dp)) {
                    FileMarkdown(
                        text = md,
                        base = "",
                        contentPadding = PaddingValues(),
                        onOpenPath = {},
                        loadImage = { imageBytes },
                    )
                }
            }
        }
        rule.waitUntil(15_000) {
            rule.onAllNodesWithContentDescription("Standalone diagram").fetchSemanticsNodes().isNotEmpty() &&
                rule.onAllNodesWithContentDescription("Linked badge").fetchSemanticsNodes().isNotEmpty()
        }
        rule.waitForIdle()
        // The PNG is wider than the 680dp prose cap, so its laid-out width distinguishes a capped paragraph from a
        // full-width one; wait for the painter to decode and scale into the column.
        rule.waitUntil(10_000) {
            runCatching {
                rule.onNodeWithContentDescription("Standalone diagram").getUnclippedBoundsInRoot().width > 700.dp
            }.getOrDefault(false)
        }

        val imageWidth = rule.onNodeWithContentDescription("Standalone diagram").getUnclippedBoundsInRoot().width
        val linkedWidth = rule.onNodeWithContentDescription("Linked badge").getUnclippedBoundsInRoot().width
        val proseWidth = rule.onNodeWithText(imageProse, substring = true).getUnclippedBoundsInRoot().width
        assertTrue(
            "widths standalone=$imageWidth linked=$linkedWidth prose=$proseWidth",
            imageWidth > 700.dp && linkedWidth > 700.dp && proseWidth > 700.dp,
        )
    }

    @Test fun inlineFormulaParagraphStaysWithinReadingMeasureOnWideScreen() {
        val formulaProse = "Comfortable document reading measure keeps a long paragraph with an inline formula inside the 640 to 680dp column on tablets."
        val md = "$formulaProse ${'$'}x+y${'$'} and the rest of the sentence."
        rule.setContent {
            PersonaTheme(darkTheme = false, reduceMotion = true, style = AppStyle.Glass) {
                Box(Modifier.testTag("file-md-math-root").width(900.dp).height(1200.dp)) {
                    FileMarkdown(
                        text = md,
                        base = "",
                        contentPadding = PaddingValues(),
                        onOpenPath = {},
                        loadImage = { null },
                    )
                }
            }
        }
        rule.waitUntil(10_000) {
            rule.onAllNodesWithText(formulaProse, substring = true).fetchSemanticsNodes().isNotEmpty()
        }
        rule.waitForIdle()

        val width = rule.onNodeWithText(formulaProse, substring = true).getUnclippedBoundsInRoot().width
        assertTrue("Inline math paragraph ($width) must stay within 640..680dp", width in 640.dp..680.dp)
    }

    private fun widePng(): ByteArray {
        val bitmap = Bitmap.createBitmap(2000, 400, Bitmap.Config.ARGB_8888)
        val out = ByteArrayOutputStream()
        bitmap.compress(Bitmap.CompressFormat.PNG, 100, out)
        return out.toByteArray()
    }
}
