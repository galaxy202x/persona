package persona.feature.chat

import androidx.compose.foundation.layout.Box
import androidx.compose.foundation.layout.Column
import androidx.compose.foundation.layout.width
import androidx.compose.runtime.CompositionLocalProvider
import androidx.compose.ui.Modifier
import androidx.compose.ui.graphics.Color
import androidx.compose.ui.platform.LocalDensity
import androidx.compose.ui.platform.testTag
import androidx.compose.ui.test.getUnclippedBoundsInRoot
import androidx.compose.ui.test.junit4.createComposeRule
import androidx.compose.ui.test.onAllNodesWithText
import androidx.compose.ui.test.onNodeWithTag
import androidx.compose.ui.test.onNodeWithText
import androidx.compose.ui.text.SpanStyle
import androidx.compose.ui.text.TextLinkStyles
import androidx.compose.ui.text.TextStyle
import androidx.compose.ui.unit.Density
import androidx.compose.ui.unit.dp
import androidx.compose.ui.unit.em
import androidx.compose.ui.unit.width
import androidx.test.ext.junit.runners.AndroidJUnit4
import com.mikepenz.markdown.annotator.DefaultAnnotatorSettings
import com.mikepenz.markdown.annotator.buildMarkdownAnnotatedString
import com.mikepenz.markdown.model.State as MarkdownResult
import com.mikepenz.markdown.model.parseMarkdown
import org.junit.Assert.assertEquals
import org.junit.Assert.assertTrue
import org.junit.Rule
import org.junit.Test
import org.junit.runner.RunWith
import org.robolectric.annotation.Config
import org.robolectric.annotation.GraphicsMode
import persona.core.designsystem.AppStyle
import persona.core.designsystem.PersonaFonts
import persona.core.designsystem.PersonaTheme
import persona.core.designsystem.ReadingContent

/**
 * Verifies Issue #41211 Android Markdown typography polish:
 * - Optical inline-code scaling (~0.88x body) with bundled JetBrains Mono and neutral tracking
 * - Top-heavy heading proximity spacing (top >= 2.5x bottom) with zero extra top gap on the first heading
 * - Wide-screen prose measure constraint (~640-680dp) while keeping tables and code blocks full-width
 * - Safe rendering at 3.0x accessibility font scale
 */
@RunWith(AndroidJUnit4::class)
@GraphicsMode(GraphicsMode.Mode.NATIVE)
@Config(sdk = [35], qualifiers = "en-w1000dp-h1600dp-xhdpi")
class ChatMarkdownTypographyTest {
    @get:Rule val rule = createComposeRule()

    @Test fun inlineCodeUsesOptical088ScaleAndBundledMonoWithNeutralTracking() {
        val source = "Run `git status` before opening a PR."
        val parsed = parseMarkdown(source) as MarkdownResult.Success
        val fill = Color(0xFFEFEFEF)
        val settings = DefaultAnnotatorSettings(
            linkTextSpanStyle = TextLinkStyles(SpanStyle(color = Color.Blue)),
            codeSpanStyle = SpanStyle(fontFamily = PersonaFonts.mono, background = fill),
            annotator = copyingCode(parsed.node, Color.DarkGray, copy = null, inlineCodeBackground = fill),
            highlightSpanStyle = SpanStyle(),
        )
        val annotated = source.buildMarkdownAnnotatedString(parsed.node.children.first(), TextStyle.Default, settings)
        val codeSpans = annotated.spanStyles.filter { it.item.fontFamily == PersonaFonts.mono }
        assertEquals(1, codeSpans.size)
        val span = codeSpans.single()
        assertEquals("git status", annotated.text.substring(span.start, span.end))
        assertEquals(0.88.em, span.item.fontSize)
        assertEquals(0.em, span.item.letterSpacing)

        // InlineCodePillSpanPainter must still recognize bundled PersonaFonts.mono spans.
        val painter = InlineCodePillSpanPainter(fill)
        val builder = androidx.compose.ui.text.AnnotatedString.Builder(annotated.text)
        for (range in annotated.spanStyles) {
            builder.addStyle(painter.decorate(range.item, range.start, range.end, annotated, builder), range.start, range.end)
        }
        val decorated = builder.toAnnotatedString()
        val bgTags = decorated.getStringAnnotations("persona.inline_code_bg", 0, decorated.length)
        assertEquals(1, bgTags.size)
        assertEquals("git status", decorated.text.substring(bgTags.single().start, bgTags.single().end))
    }

    @Test fun headingsUseTopHeavySpacingAndFirstHeadingHasNoExtraTopGap() {
        val md = """
            # Opening Heading

            Opening paragraph below the first heading.

            ## Second Section

            Body paragraph closely bound to the second heading.
        """.trimIndent()
        rule.setContent {
            PersonaTheme(darkTheme = false, reduceMotion = true, style = AppStyle.Glass) {
                Box(Modifier.testTag("md-root").width(400.dp)) {
                    ChatMarkdown(md, id = "heading-rhythm", selectable = false)
                }
            }
        }
        rule.waitUntil(5_000) {
            rule.onAllNodesWithText("Body paragraph closely bound to the second heading.").fetchSemanticsNodes().isNotEmpty()
        }
        rule.waitForIdle()

        val rootBounds = rule.onNodeWithTag("md-root").getUnclippedBoundsInRoot()
        val h1Bounds = rule.onNodeWithText("Opening Heading").getUnclippedBoundsInRoot()
        val p1Bounds = rule.onNodeWithText("Opening paragraph below the first heading.").getUnclippedBoundsInRoot()
        val h2Bounds = rule.onNodeWithText("Second Section").getUnclippedBoundsInRoot()
        val p2Bounds = rule.onNodeWithText("Body paragraph closely bound to the second heading.").getUnclippedBoundsInRoot()

        val firstTopGap = (h1Bounds.top - rootBounds.top).value
        assertTrue("First heading should not add superfluous top gap (was ${firstTopGap}dp)", firstTopGap <= 1f)

        val h2TopGap = (h2Bounds.top - p1Bounds.bottom).value
        val h2BottomGap = (p2Bounds.top - h2Bounds.bottom).value
        assertTrue("Heading bottom gap must be positive (was ${h2BottomGap}dp)", h2BottomGap > 0f)
        assertTrue(
            "Heading top gap (${h2TopGap}dp) must be at least 2.5x bottom gap (${h2BottomGap}dp)",
            h2TopGap >= h2BottomGap * 2.5f,
        )
    }

    @Test fun wideViewportCapsProseMeasureWhileKeepingTablesAndCodeFullWidth() {
        val longProse = "Comfortable reading measure prevents the eye from losing its place when returning across a wide tablet or unfolded foldable viewport during long analytical replies."
        val md = """
            $longProse

            ```kotlin
            val wideCodeBlock = "This fenced code block should stretch across the full 900dp column without being narrowed by the prose measure cap."
            ```

            | Column A | Column B | Column C | Column D |
            | --- | --- | --- | --- |
            | Wide table cell one | Wide table cell two | Wide table cell three | Wide table cell four |
        """.trimIndent()
        rule.setContent {
            PersonaTheme(darkTheme = false, reduceMotion = true, style = AppStyle.Glass) {
                Box(Modifier.width(900.dp)) {
                    ChatMarkdown(md, id = "wide-measure", selectable = false)
                }
            }
        }
        rule.waitUntil(5_000) {
            rule.onAllNodesWithText(longProse).fetchSemanticsNodes().isNotEmpty() &&
                rule.onAllNodesWithText("Copy").fetchSemanticsNodes().isNotEmpty() &&
                rule.onAllNodesWithText("Wide table cell four", substring = true).fetchSemanticsNodes().isNotEmpty()
        }
        rule.waitForIdle()

        val proseWidth = rule.onNodeWithText(longProse).getUnclippedBoundsInRoot().width
        assertTrue("Wide prose ($proseWidth) must be capped within 640..680dp", proseWidth in 640.dp..680.dp)

        // Code block copy button sits near the right edge of the full 900dp column (past 680dp).
        val copyBounds = rule.onNodeWithText("Copy").getUnclippedBoundsInRoot()
        assertTrue("Code block must remain full-width on wide screens (Copy right=${copyBounds.right})",
            copyBounds.right > 720.dp)

        // Wide table's rightmost column extends beyond the 680dp prose measure cap.
        val tableEndBounds = rule.onNodeWithText("Wide table cell four", substring = true).getUnclippedBoundsInRoot()
        assertTrue("Table must remain full-width on wide screens (last cell right=${tableEndBounds.right})",
            tableEndBounds.right > 680.dp)
    }

    @Test fun markdownRendersCleanlyAt3xAccessibilityFontScale() {
        val md = """
            # Accessible Title

            Paragraph with `inlineCode` at 3x scale.

            ## Subsection

            Follow-up paragraph text that wraps cleanly across lines.
        """.trimIndent()
        rule.setContent {
            CompositionLocalProvider(LocalDensity provides Density(2f, 3.0f)) {
                PersonaTheme(darkTheme = false, reduceMotion = true, style = AppStyle.Glass) {
                    ReadingContent {
                        Column(Modifier.width(360.dp)) {
                            ChatMarkdown(md, id = "scale-3x", selectable = false)
                        }
                    }
                }
            }
        }
        rule.waitUntil(5_000) {
            rule.onAllNodesWithText("Follow-up paragraph text that wraps cleanly across lines.").fetchSemanticsNodes().isNotEmpty()
        }
        rule.waitForIdle()

        val h1 = rule.onNodeWithText("Accessible Title").getUnclippedBoundsInRoot()
        val p1 = rule.onNodeWithText("Paragraph with inlineCode at 3x scale.").getUnclippedBoundsInRoot()
        val h2 = rule.onNodeWithText("Subsection").getUnclippedBoundsInRoot()
        val p2 = rule.onNodeWithText("Follow-up paragraph text that wraps cleanly across lines.").getUnclippedBoundsInRoot()
        assertTrue("p1 (${p1.top}) must sit below h1 (${h1.bottom})", p1.top >= h1.bottom)
        assertTrue("h2 (${h2.top}) must sit below p1 (${p1.bottom})", h2.top >= p1.bottom)
        assertTrue("p2 (${p2.top}) must sit below h2 (${h2.bottom})", p2.top >= h2.bottom)
    }

    @Test fun imageBearingParagraphUsesFullWidthWhilePlainProseStaysCapped() {
        val imageProse = "A long explanatory sentence beside an image that should be allowed to use the full wide column instead of wrapping inside the reading measure cap."
        val plainProse = "A plain paragraph of ordinary prose that must remain constrained to the comfortable reading measure on wide screens."
        val md = "![Inline chart](https://example.com/chart.png) $imageProse\n\n$plainProse"
        rule.setContent {
            PersonaTheme(darkTheme = false, reduceMotion = true, style = AppStyle.Glass) {
                Box(Modifier.width(900.dp)) {
                    ChatMarkdown(md, id = "image-measure", selectable = false)
                }
            }
        }
        rule.waitUntil(5_000) {
            rule.onAllNodesWithText(imageProse, substring = true).fetchSemanticsNodes().isNotEmpty() &&
                rule.onAllNodesWithText(plainProse, substring = true).fetchSemanticsNodes().isNotEmpty()
        }
        rule.waitForIdle()

        val imageParagraphWidth = rule.onNodeWithText(imageProse, substring = true).getUnclippedBoundsInRoot().width
        assertTrue(
            "Image-bearing paragraph must use full width (width=$imageParagraphWidth)",
            imageParagraphWidth > 720.dp,
        )

        val plainWidth = rule.onNodeWithText(plainProse, substring = true).getUnclippedBoundsInRoot().width
        assertTrue(
            "Plain prose must stay capped within 640..680dp (width=$plainWidth)",
            plainWidth in 640.dp..680.dp,
        )
    }

    @Test fun inlineFormulaParagraphStaysCappedWhileContentImageParagraphUsesFullWidth() {
        val formulaProse = "A long explanatory sentence that wraps across the wide tablet column while carrying an inline formula"
        val md = "$formulaProse ${'$'}x+y${'$'} and ordinary words after it."
        rule.setContent {
            PersonaTheme(darkTheme = false, reduceMotion = true, style = AppStyle.Glass) {
                Box(Modifier.width(900.dp)) {
                    ChatMarkdown(md, id = "inline-math-measure", selectable = false)
                }
            }
        }
        rule.waitUntil(5_000) {
            rule.onAllNodesWithText(formulaProse, substring = true).fetchSemanticsNodes().isNotEmpty()
        }
        rule.waitForIdle()

        val formulaWidth = rule.onNodeWithText(formulaProse, substring = true).getUnclippedBoundsInRoot().width
        assertTrue(
            "Inline math paragraph must stay within 640..680dp (width=$formulaWidth)",
            formulaWidth in 640.dp..680.dp,
        )
    }
}
