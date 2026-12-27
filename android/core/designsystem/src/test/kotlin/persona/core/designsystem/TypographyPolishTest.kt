package persona.core.designsystem

import androidx.compose.foundation.layout.Column
import androidx.compose.foundation.layout.width
import androidx.compose.material3.Text
import androidx.compose.runtime.CompositionLocalProvider
import androidx.compose.ui.Modifier
import androidx.compose.ui.platform.LocalDensity
import androidx.compose.ui.test.junit4.createComposeRule
import androidx.compose.ui.text.TextLayoutResult
import androidx.compose.ui.unit.Density
import androidx.compose.ui.unit.TextUnit
import androidx.compose.ui.unit.dp
import androidx.compose.ui.unit.em
import androidx.test.ext.junit.runners.AndroidJUnit4
import com.mikepenz.markdown.model.State as MarkdownResult
import com.mikepenz.markdown.model.parseMarkdown
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertTrue
import org.junit.Rule
import org.junit.Test
import org.junit.runner.RunWith
import org.robolectric.annotation.Config
import org.robolectric.annotation.GraphicsMode

/**
 * Verifies Issue #41211 Android typography alignment:
 * - Glass long-form reading line heights matching `spec/tokens/type.json` ratios
 * - Glass bundled JetBrains Mono parity (`PersonaFonts.mono`)
 * - Size-tuned `em` letter-spacing across Glass, Brief, and Board
 * - 3.0x accessibility font scaling without clipping or line overlap
 */
@RunWith(AndroidJUnit4::class)
@GraphicsMode(GraphicsMode.Mode.NATIVE)
@Config(sdk = [35], qualifiers = "en-w400dp-h1200dp-xhdpi")
class TypographyPolishTest {
    @get:Rule val rule = createComposeRule()

    @Test fun glassLongFormStylesHaveExplicitSpecLineHeightsAndBundledMono() {
        val glass = Types.Glass
        assertEquals(Tokens.TypeGlass.Body.size * Tokens.Type.Body.lineHeight, glass.body.lineHeight)
        assertEquals(Tokens.TypeGlass.Body.size * Tokens.Type.Body.lineHeight, glass.bodyStrong.lineHeight)
        assertEquals(Tokens.TypeGlass.Secondary.size * Tokens.Type.Secondary.lineHeight, glass.callout.lineHeight)
        assertEquals(Tokens.TypeGlass.Body.size * Tokens.Type.Body.lineHeight, glass.voice.lineHeight)
        assertEquals(Tokens.Type.Code.size * Tokens.Type.Code.lineHeight, glass.code.lineHeight)
        assertEquals(Tokens.Type.Label.size * Tokens.Type.Code.lineHeight, glass.codeSmall.lineHeight)

        // Glass code roles match Brief and Board by using the bundled JetBrains Mono variable font.
        assertEquals(PersonaFonts.mono, glass.code.fontFamily)
        assertEquals(PersonaFonts.mono, glass.codeSmall.fontFamily)
        assertTrue(glass.code.fontFeatureSettings?.contains("\"liga\" 0") == true)
        assertTrue(glass.code.fontFeatureSettings?.contains("\"calt\" 0") == true)
    }

    @Test fun allThreeStylesExposeSizeTunedEmLetterSpacing() {
        for (style in AppStyle.entries) {
            val t = Types.of(style)
            val allRoles = listOf(
                "largeTitle" to t.largeTitle,
                "title" to t.title,
                "headline" to t.headline,
                "body" to t.body,
                "bodyStrong" to t.bodyStrong,
                "callout" to t.callout,
                "caption" to t.caption,
                "micro" to t.micro,
                "label" to t.label,
                "labelSmall" to t.labelSmall,
                "number" to t.number,
                "voice" to t.voice,
                "code" to t.code,
                "codeSmall" to t.codeSmall,
            )
            for ((name, textStyle) in allRoles) {
                assertTrue("$style.$name letterSpacing must be in em (was ${textStyle.letterSpacing})",
                    textStyle.letterSpacing.isEm)
            }
            // Large headings tighten progressively; prose stays subtle; small captions/eyebrows open slightly.
            assertTrue("$style largeTitle tracking must be negative", t.largeTitle.letterSpacing.value < 0f)
            assertTrue("$style largeTitle tighter than title",
                t.largeTitle.letterSpacing.value < t.title.letterSpacing.value)
            assertTrue("$style title tighter than headline",
                t.title.letterSpacing.value < t.headline.letterSpacing.value)
            assertTrue("$style headline tighter than body",
                t.headline.letterSpacing.value < t.body.letterSpacing.value)
            assertEquals("$style body tracking", (-0.01).em, t.body.letterSpacing)
            assertEquals("$style bodyStrong tracking", (-0.01).em, t.bodyStrong.letterSpacing)
            assertTrue("$style caption tracking must be positive", t.caption.letterSpacing.value > 0f)
            assertEquals("$style label tracking stays neutral for single-line controls", 0.em, t.label.letterSpacing)
            assertEquals("$style labelSmall tracking stays neutral for compact controls", 0.em, t.labelSmall.letterSpacing)
            assertTrue("$style micro tracking must be looser than caption",
                t.micro.letterSpacing.value > t.caption.letterSpacing.value)
            // Monospace resets tracking to neutral so code never inherits prose negative tracking.
            assertEquals("$style code tracking", 0.em, t.code.letterSpacing)
            assertEquals("$style codeSmall tracking", 0.em, t.codeSmall.letterSpacing)
            // Explicit lineHeights use sp (never em) so density.toDp() conversions remain safe.
            assertFalse("$style body lineHeight must not be em", t.body.lineHeight.isEm)
            assertTrue("$style body lineHeight must be specified", t.body.lineHeight != TextUnit.Unspecified)
        }
    }

    @Test fun readingStylesScaleCleanlyUpTo3xWithoutClippingOrOverlap() {
        val layouts = LinkedHashMap<Float, TextLayoutResult>()
        rule.setContent {
            Column(Modifier.width(360.dp)) {
                for (scale in listOf(1.0f, 2.0f, 3.0f)) {
                    CompositionLocalProvider(LocalDensity provides Density(2f, scale)) {
                        PersonaTheme(reduceMotion = true, style = AppStyle.Glass) {
                            ReadingContent {
                                Text(
                                    text = "Typography scales smoothly across compact phones and 3.0x accessibility sizes.",
                                    style = PersonaTheme.type.body,
                                    onTextLayout = { layouts[scale] = it },
                                )
                            }
                        }
                    }
                }
            }
        }
        rule.waitForIdle()
        val l1 = checkNotNull(layouts[1.0f])
        val l2 = checkNotNull(layouts[2.0f])
        val l3 = checkNotNull(layouts[3.0f])
        assertTrue("2x height (${l2.size.height}) must exceed 1x (${l1.size.height})", l2.size.height > l1.size.height)
        assertTrue("3x height (${l3.size.height}) must exceed 2x (${l2.size.height})", l3.size.height > l2.size.height)
        for ((scale, layout) in layouts) {
            assertFalse("scale=$scale must not overflow height", layout.didOverflowHeight)
            assertFalse("scale=$scale must not overflow width", layout.didOverflowWidth)
            for (line in 1 until layout.lineCount) {
                assertTrue("scale=$scale line $line must not overlap previous line",
                    layout.getLineTop(line) >= layout.getLineBottom(line - 1) - 1f)
            }
        }
    }

    @Test fun markdownProseHelperCoversInlineCodeHeadingRhythmAndWideMeasure() {
        // Inline-code optical scaling across all three themes.
        assertEquals(0.88f, INLINE_CODE_SCALE, 0f)
        assertEquals(0.88.em, InlineCodeFontSize)
        for (style in AppStyle.entries) {
            val t = Types.of(style)
            val inline = t.markdownInlineCode()
            assertEquals("$style inlineCode fontFamily", PersonaFonts.mono, inline.fontFamily)
            assertEquals("$style inlineCode size", t.body.fontSize * 0.88f, inline.fontSize)
            assertEquals("$style inlineCode tracking", 0.em, inline.letterSpacing)
            assertEquals("$style inlineCode features", CodeFontFeatures, inline.fontFeatureSettings)
            assertEquals("$style inlineCode lineHeight", TextUnit.Unspecified, inline.lineHeight)
        }

        // Heading proximity spacing across H1..H6 in both Standard and Compact densities.
        assertTrue("ProseMaxWidth ($ProseMaxWidth) must be in 640..680dp", ProseMaxWidth in 640.dp..680.dp)
        try {
            for (density in listOf(LayoutDensity.Standard, LayoutDensity.Compact)) {
                LayoutDensity.apply(density)
                for (level in 1..6) {
                    val first = MarkdownProse.headingSpacing(level, isFirst = true)
                    assertEquals("H$level first top ($density)", Tokens.Space.flush, first.top)
                    assertTrue("H$level first bottom ($density) must be positive", first.bottom > 0.dp)

                    val nested = MarkdownProse.headingSpacing(level, isFirst = false)
                    assertTrue(
                        "H$level ($density) top (${nested.top}) must be >= 2.5x bottom (${nested.bottom})",
                        nested.top.value >= nested.bottom.value * 2.5f,
                    )
                }
            }
        } finally {
            LayoutDensity.apply(LayoutDensity.Default)
        }

        // Measure-cap classification: pure text caps at ProseMaxWidth; tables, code, and containers holding them stay full-width.
        val sample = """
            # Heading

            A paragraph of prose.

            - Plain bullet item

            > Plain quote block

            - List item with wide code:

              ```kotlin
              val x = 1
              ```

            | A | B |
            | --- | --- |
            | 1 | 2 |

            ```sh
            echo wide
            ```
        """.trimIndent()
        val parsed = parseMarkdown(sample, flavour = PersonaGfmFlavourDescriptor()) as MarkdownResult.Success
        val blocks = parsed.node.children.filter {
            it.type.name !in setOf("EOL", "WHITE_SPACE")
        }
        assertEquals(7, blocks.size)
        assertTrue("heading caps measure", MarkdownProse.shouldCapMeasure(blocks[0], sample))
        assertTrue("paragraph caps measure", MarkdownProse.shouldCapMeasure(blocks[1], sample))
        assertTrue("plain list caps measure", MarkdownProse.shouldCapMeasure(blocks[2], sample))
        assertTrue("plain quote caps measure", MarkdownProse.shouldCapMeasure(blocks[3], sample))
        assertFalse("list containing code fence stays full-width", MarkdownProse.shouldCapMeasure(blocks[4], sample))
        assertFalse("table stays full-width", MarkdownProse.shouldCapMeasure(blocks[5], sample))
        assertFalse("fenced code block stays full-width", MarkdownProse.shouldCapMeasure(blocks[6], sample))
    }

    @Test fun imageBearingParagraphsAreNotCappedWhilePlainProseIs() {
        val sample = """
            ![Standalone diagram](diagram.png)

            [![Linked badge](badge.png)](https://example.com)

            Image followed by prose ![inline](inline.png) on the same line.

            Plain prose paragraph that stays on the measure.

            # Heading with image ![h](h.png)
        """.trimIndent()
        val parsed = parseMarkdown(sample, flavour = PersonaGfmFlavourDescriptor()) as MarkdownResult.Success
        val paragraphs = parsed.node.children.filter { it.type.name == "PARAGRAPH" }
        assertEquals(4, paragraphs.size)
        assertFalse("standalone image paragraph stays full-width", MarkdownProse.shouldCapMeasure(paragraphs[0], sample))
        assertFalse("link-wrapped image paragraph stays full-width", MarkdownProse.shouldCapMeasure(paragraphs[1], sample))
        assertFalse("image-plus-text paragraph stays full-width", MarkdownProse.shouldCapMeasure(paragraphs[2], sample))
        assertTrue("plain paragraph caps measure", MarkdownProse.shouldCapMeasure(paragraphs[3], sample))

        val heading = parsed.node.children.first { MarkdownProse.headingLevel(it.type) > 0 }
        assertFalse("heading carrying an image stays full-width", MarkdownProse.shouldCapMeasure(heading, sample))
    }

    @Test fun inlineFormulaImagesStayOnProseMeasureAcrossBlocksWhileContentImagesAndDisplayMathStayWide() {
        // MathMarkdown.rewrite turns inline $...$ into an inline persona-math: image that renders at body-text size;
        // it must behave like prose, not like a content image that needs the full column.
        fun cap(md: String, block: Int = 0): Boolean {
            val rewritten = MathMarkdown.rewrite(md)
            val parsed = parseMarkdown(rewritten, flavour = PersonaGfmFlavourDescriptor()) as MarkdownResult.Success
            val blocks = parsed.node.children.filter { it.type.name !in setOf("EOL", "WHITE_SPACE") }
            return MarkdownProse.shouldCapMeasure(blocks[block], rewritten)
        }

        assertTrue("paragraph with inline math keeps the measure", cap("A formula \$x+y\$ flows with the prose."))
        assertTrue("heading with inline math keeps the measure", cap("# Heading \$a=b\$"))
        assertTrue("list item with inline math keeps the measure", cap("- Item \$c\$"))
        assertTrue("quote with inline math keeps the measure", cap("> Quote \$d\$"))

        // A real content image keeps the block full-width, even when inline math shares the same line.
        assertFalse("standalone image stays full-width", cap("![diagram](diagram.png)"))
        assertFalse("link-wrapped image stays full-width", cap("[![badge](badge.png)](https://example.com)"))
        assertFalse("math beside a content image stays full-width", cap("Text \$x\$ then ![img](img.png) inline."))
        assertFalse("reference-style image stays full-width", cap("![ref][r]\n\n[r]: ref.png"))
        assertFalse("display math fence stays full-width", cap("$$\nx=y\n$$"))
        assertFalse("table stays full-width", cap("| A | B |\n| --- | --- |\n| 1 | 2 |"))
        assertFalse("code fence stays full-width", cap("```kotlin\nval x = 1\n```"))

        // Percent-encoded TeX (braces, backslashes) keeps the destination intact and recognizable.
        val complex = MathMarkdown.rewrite("A complex formula \$\\frac{a}{b}\$ here.")
        val complexParsed = parseMarkdown(complex, flavour = PersonaGfmFlavourDescriptor()) as MarkdownResult.Success
        val complexParagraph = complexParsed.node.children.first { it.type.name == "PARAGRAPH" }
        assertTrue(
            "percent-encoded inline formula keeps the measure",
            MarkdownProse.shouldCapMeasure(complexParagraph, complex),
        )

        // A source slice shorter than the node offsets must fail closed as a wide content image, never throw.
        val imageMd = "![diagram](diagram.png)"
        val imageParsed = parseMarkdown(imageMd, flavour = PersonaGfmFlavourDescriptor()) as MarkdownResult.Success
        val imageParagraph = imageParsed.node.children.first { it.type.name == "PARAGRAPH" }
        assertFalse(
            "out-of-range source fails closed as a content image",
            MarkdownProse.shouldCapMeasure(imageParagraph, "abc"),
        )
    }
}
