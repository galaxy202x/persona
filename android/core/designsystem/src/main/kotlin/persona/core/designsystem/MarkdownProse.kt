package persona.core.designsystem

import androidx.compose.runtime.Immutable
import androidx.compose.ui.unit.Dp
import androidx.compose.ui.unit.TextUnit
import androidx.compose.ui.unit.em
import androidx.compose.ui.text.TextStyle
import org.intellij.markdown.IElementType
import org.intellij.markdown.MarkdownElementTypes
import org.intellij.markdown.ast.ASTNode
import org.intellij.markdown.flavours.gfm.GFMElementTypes

/** Optical inline-code ratio relative to surrounding body text (~0.88x matches Web/Harmony calibration). */
const val INLINE_CODE_SCALE: Float = 0.88f

/** Relative `em` inline-code font size for nested [androidx.compose.ui.text.SpanStyle]s inside paragraphs and headings. */
val InlineCodeFontSize: TextUnit = 0.88.em

/**
 * Comfortable prose line width (680dp) for Markdown text blocks on tablets and unfolded foldables.
 * Derived from [ReadingWidth] and non-density-scaled standard tokens so compact density never narrows reading lines;
 * tables, code blocks, math, diagrams and cards remain full-width.
 */
val ProseMaxWidth: Dp = ReadingWidth - Tokens.Space.Standard.xxl * 2 - Tokens.Space.Standard.l

@Immutable
data class MarkdownHeadingSpacing(val top: Dp, val bottom: Dp)

/** Shared Markdown typography and layout helpers reused across Chat, File, and Knowledge surfaces. */
object MarkdownProse {
    private val wideBlockTypes = setOf(
        GFMElementTypes.TABLE,
        MarkdownElementTypes.CODE_FENCE,
        MarkdownElementTypes.CODE_BLOCK,
        MarkdownElementTypes.IMAGE,
    )

    private val proseContainerTypes = setOf(
        MarkdownElementTypes.BLOCK_QUOTE,
        MarkdownElementTypes.ORDERED_LIST,
        MarkdownElementTypes.UNORDERED_LIST,
        GFMElementTypes.ALERT,
    )

    fun headingLevel(type: IElementType): Int = when (type) {
        MarkdownElementTypes.ATX_1, MarkdownElementTypes.SETEXT_1 -> 1
        MarkdownElementTypes.ATX_2, MarkdownElementTypes.SETEXT_2 -> 2
        MarkdownElementTypes.ATX_3 -> 3
        MarkdownElementTypes.ATX_4 -> 4
        MarkdownElementTypes.ATX_5 -> 5
        MarkdownElementTypes.ATX_6 -> 6
        else -> 0
    }

    /**
     * Top-heavy proximity spacing for headings (`top >= 2.5x bottom`), with zero leading top gap when the heading is
     * the first block of a message or document.
     */
    fun headingSpacing(level: Int, isFirst: Boolean): MarkdownHeadingSpacing = when (level) {
        1 -> MarkdownHeadingSpacing(
            top = if (isFirst) Tokens.Space.flush else Tokens.Space.xl,
            bottom = Tokens.Space.xs,
        )
        2 -> MarkdownHeadingSpacing(
            top = if (isFirst) Tokens.Space.flush else Tokens.Space.l + Tokens.Space.xs,
            bottom = Tokens.Space.xs,
        )
        3 -> MarkdownHeadingSpacing(
            top = if (isFirst) Tokens.Space.flush else Tokens.Space.l,
            bottom = Tokens.Space.xs,
        )
        in 4..6 -> MarkdownHeadingSpacing(
            top = if (isFirst) Tokens.Space.flush else Tokens.Space.m,
            bottom = Tokens.Space.xxs,
        )
        else -> MarkdownHeadingSpacing(Tokens.Space.flush, Tokens.Space.flush)
    }

    /**
     * Whether a top-level Markdown block should be constrained to [ProseMaxWidth] on wide screens.
     * Pure text blocks (paragraphs, headings, and lists/quotes without nested wide blocks) cap their line measure,
     * while tables, code blocks, images, and containers holding them stay free to use the full available width.
     * Wide blocks nested inside a paragraph (a standalone image, a link-wrapped image, or an inline image) are
     * detected recursively, so image-bearing paragraphs are not capped either.
     *
     * [source] is the exact Markdown text that was parsed, used to read an image's link destination. Inline formulas
     * are rewritten to `persona-math:` images and render at body-text size, so they count as prose rather than as
     * content images; reference-style images without an inline destination stay wide.
     */
    fun shouldCapMeasure(node: ASTNode, source: String): Boolean = when {
        node.type == MarkdownElementTypes.PARAGRAPH ||
            headingLevel(node.type) > 0 ||
            node.type in proseContainerTypes -> !containsWideBlock(node, source)
        else -> false
    }

    private fun containsWideBlock(node: ASTNode, source: String): Boolean {
        if (node.type in wideBlockTypes) {
            if (node.type == MarkdownElementTypes.IMAGE && isInlineMathImage(node, source)) return false
            return true
        }
        return node.children.any { containsWideBlock(it, source) }
    }

    /**
     * Whether [image] is an inline formula produced by [MathMarkdown] (`![…](persona-math:…)`). The destination is
     * read from [source] at the node's LINK_DESTINATION range, so the check stays bounded by the parsed text.
     * Reference-style images have no inline destination, and an unreadable or out-of-range destination fails closed
     * as a content image.
     */
    private fun isInlineMathImage(image: ASTNode, source: String): Boolean {
        val destination = image.findLinkDestination() ?: return false
        val start = destination.startOffset
        val end = destination.endOffset
        if (start < 0 || end < start || end > source.length) return false
        val raw = source.substring(start, end)
        val url = if (raw.length >= 2 && raw.startsWith("<") && raw.endsWith(">")) {
            raw.substring(1, raw.length - 1)
        } else raw
        return MathMarkdown.tex(url) != null
    }

    private fun ASTNode.findLinkDestination(): ASTNode? {
        if (type == MarkdownElementTypes.LINK_DESTINATION) return this
        for (child in children) {
            child.findLinkDestination()?.let { return it }
        }
        return null
    }
}

/** Inline-code [TextStyle] optically scaled to [INLINE_CODE_SCALE] of [base] with neutral mono tracking. */
fun PersonaType.markdownInlineCode(base: TextStyle = body): TextStyle = code.copy(
    fontSize = if (base.fontSize.isSp) base.fontSize * INLINE_CODE_SCALE else InlineCodeFontSize,
    lineHeight = TextUnit.Unspecified,
    letterSpacing = TypeTracking.code,
    fontFeatureSettings = CodeFontFeatures,
)
