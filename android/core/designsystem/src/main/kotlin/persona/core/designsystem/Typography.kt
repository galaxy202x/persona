package persona.core.designsystem

import androidx.compose.runtime.Immutable
import androidx.compose.ui.text.TextStyle
import androidx.compose.ui.text.font.Font
import androidx.compose.ui.text.font.FontFamily
import androidx.compose.ui.text.font.FontVariation
import androidx.compose.ui.text.font.FontWeight
import androidx.compose.ui.unit.TextUnit
import androidx.compose.ui.unit.em
import androidx.compose.ui.unit.sp

/** Tabular figures keep times and counts from jittering as they change. */
internal const val TabularFigures = "tnum"

/** Disable monospace programming ligatures so operators (`!=`, `->`, `===`) keep distinct glyphs. */
const val CodeFontFeatures = "\"liga\" 0, \"calt\" 0"

/**
 * Size-tuned tracking in relative `em` units so proportions stay intact across system font scaling up to 3.0x:
 * display/headings tighten subtly, body prose stays gentle, small captions/eyebrows open slightly, and monospace resets
 * to neutral.
 */
object TypeTracking {
    val largeTitle: TextUnit = (-0.025).em
    val title: TextUnit = (-0.02).em
    val headline: TextUnit = (-0.015).em
    val body: TextUnit = (-0.01).em
    val callout: TextUnit = (-0.005).em
    val label: TextUnit = 0.em
    val caption: TextUnit = 0.01.em
    val labelSmall: TextUnit = 0.em
    val micro: TextUnit = 0.02.em
    val number: TextUnit = (-0.02).em
    val code: TextUnit = 0.em
}

/**
 * Bundled Latin faces (OFL, licences in assets/licenses). Chinese always falls back to the system font, so each
 * style keeps the phone's own CJK glyphs.
 */
object PersonaFonts {
    private fun variable(res: Int, vararg weights: Int) = FontFamily(
        weights.map { Font(res, FontWeight(it), variationSettings = FontVariation.Settings(FontVariation.weight(it))) },
    )

    val manrope = variable(R.font.manrope, 400, 500, 600, 700, 800)
    val sora = variable(R.font.sora, 300, 400, 500, 600, 700)
    val mono = variable(R.font.jetbrains_mono, 400, 500, 600)
    val barlow = FontFamily(
        Font(R.font.barlow_sc_regular, FontWeight.Normal),
        Font(R.font.barlow_sc_medium, FontWeight.Medium),
        Font(R.font.barlow_sc_semibold, FontWeight.SemiBold),
    )
}

/**
 * The type scale of one style. Sizes never go below 12sp; numbers that change in place use [number] or [micro]
 * (tabular figures).
 */
@Immutable
data class PersonaType(
    /** Root page titles that scroll with the content. */
    val largeTitle: TextStyle,
    /** Bar titles, card and sheet titles. */
    val title: TextStyle,
    /** Row titles and section headings. */
    val headline: TextStyle,
    val body: TextStyle,
    val bodyStrong: TextStyle,
    /** Secondary text inside rows and cards. */
    val callout: TextStyle,
    /** Metadata, hints, section captions. */
    val caption: TextStyle,
    /** Times, counts and other small numbers. */
    val micro: TextStyle,
    /** Button labels. */
    val label: TextStyle,
    val labelSmall: TextStyle,
    /** Large counters (the board's bay counts, hub facts). */
    val number: TextStyle,
    /** Persona speaking: the briefing sentence on the home page. */
    val voice: TextStyle,
    val code: TextStyle,
    val codeSmall: TextStyle,
)

internal object Types {
    private fun scale(
        display: FontFamily, text: FontFamily, numbers: FontFamily,
        largeTitle: TextStyle, number: TextStyle, voice: TextStyle,
        title: TextStyle = TextStyle(fontFamily = display, fontSize = 18.sp, lineHeight = 25.sp, fontWeight = FontWeight.SemiBold, letterSpacing = TypeTracking.title),
    ) = PersonaType(
        largeTitle = largeTitle,
        title = title,
        headline = TextStyle(fontFamily = text, fontSize = 16.sp, lineHeight = 22.sp, fontWeight = FontWeight.SemiBold, letterSpacing = TypeTracking.headline),
        body = TextStyle(fontFamily = text, fontSize = 15.sp, lineHeight = 24.sp, fontWeight = FontWeight.Normal, letterSpacing = TypeTracking.body),
        bodyStrong = TextStyle(fontFamily = text, fontSize = 15.sp, lineHeight = 24.sp, fontWeight = FontWeight.SemiBold, letterSpacing = TypeTracking.body),
        callout = TextStyle(fontFamily = text, fontSize = 14.sp, lineHeight = 21.sp, fontWeight = FontWeight.Normal, letterSpacing = TypeTracking.callout),
        caption = TextStyle(fontFamily = text, fontSize = 13.sp, lineHeight = 18.sp, fontWeight = FontWeight.Medium, letterSpacing = TypeTracking.caption),
        micro = TextStyle(fontFamily = numbers, fontSize = 12.sp, lineHeight = 16.sp, fontWeight = FontWeight.Medium, letterSpacing = TypeTracking.micro, fontFeatureSettings = TabularFigures),
        label = TextStyle(fontFamily = text, fontSize = 15.sp, lineHeight = 20.sp, fontWeight = FontWeight.SemiBold, letterSpacing = TypeTracking.label),
        labelSmall = TextStyle(fontFamily = text, fontSize = 13.sp, lineHeight = 18.sp, fontWeight = FontWeight.SemiBold, letterSpacing = TypeTracking.labelSmall),
        number = number,
        voice = voice,
        code = TextStyle(fontFamily = PersonaFonts.mono, fontSize = 13.sp, lineHeight = 20.sp, fontWeight = FontWeight.Normal, letterSpacing = TypeTracking.code, fontFeatureSettings = CodeFontFeatures),
        codeSmall = TextStyle(fontFamily = PersonaFonts.mono, fontSize = 12.sp, lineHeight = 18.sp, fontWeight = FontWeight.Normal, letterSpacing = TypeTracking.code, fontFeatureSettings = CodeFontFeatures),
    )

    // Native system metrics for compact chrome, with explicit spec/tokens/type.json lineHeight ratios on reading styles.
    private fun system(
        size: TextUnit,
        weight: FontWeight = FontWeight.Normal,
        lineHeight: TextUnit = TextUnit.Unspecified,
        letterSpacing: TextUnit = TextUnit.Unspecified,
    ) = TextStyle(
        fontFamily = FontFamily.Default,
        fontSize = size,
        lineHeight = lineHeight,
        fontWeight = weight,
        letterSpacing = letterSpacing,
    )

    // Shared iPhone levels for chrome, with Android's documented long-form reading sizes (#5780) and spec ratios (#41211).
    val Glass = PersonaType(
        largeTitle = system(Tokens.Type.Display.size, Tokens.Type.Display.weight, letterSpacing = TypeTracking.largeTitle),
        title = system(Tokens.Type.Title.size, Tokens.Type.Title.weight, letterSpacing = TypeTracking.title),
        headline = system(Tokens.Type.Heading.size, Tokens.Type.Heading.weight, letterSpacing = TypeTracking.headline),
        body = system(
            Tokens.TypeGlass.Body.size,
            Tokens.Type.Body.weight,
            lineHeight = Tokens.TypeGlass.Body.size * Tokens.Type.Body.lineHeight,
            letterSpacing = TypeTracking.body,
        ),
        bodyStrong = system(
            Tokens.TypeGlass.Body.size,
            FontWeight.SemiBold,
            lineHeight = Tokens.TypeGlass.Body.size * Tokens.Type.Body.lineHeight,
            letterSpacing = TypeTracking.body,
        ),
        callout = system(
            Tokens.TypeGlass.Secondary.size,
            Tokens.Type.Secondary.weight,
            lineHeight = Tokens.TypeGlass.Secondary.size * Tokens.Type.Secondary.lineHeight,
            letterSpacing = TypeTracking.callout,
        ),
        caption = system(Tokens.Type.Caption.size, Tokens.Type.Caption.weight, letterSpacing = TypeTracking.caption),
        micro = system(Tokens.Type.Label.size, Tokens.Type.Label.weight, letterSpacing = TypeTracking.micro).copy(fontFeatureSettings = TabularFigures),
        label = system(Tokens.Type.Heading.size, Tokens.Type.Heading.weight, letterSpacing = TypeTracking.label),
        labelSmall = system(Tokens.TypeGlass.Secondary.size, FontWeight.Medium, letterSpacing = TypeTracking.labelSmall),
        number = system(Tokens.Type.Display.size, Tokens.Type.Display.weight, letterSpacing = TypeTracking.number).copy(fontFeatureSettings = TabularFigures),
        voice = system(
            Tokens.TypeGlass.Body.size,
            Tokens.Type.Body.weight,
            lineHeight = Tokens.TypeGlass.Body.size * Tokens.Type.Body.lineHeight,
            letterSpacing = TypeTracking.body,
        ),
        code = system(
            Tokens.Type.Code.size,
            Tokens.Type.Code.weight,
            lineHeight = Tokens.Type.Code.size * Tokens.Type.Code.lineHeight,
            letterSpacing = TypeTracking.code,
        ).copy(fontFamily = PersonaFonts.mono, fontFeatureSettings = CodeFontFeatures),
        // iOS has one code level; the smaller code takes the label level's size.
        codeSmall = system(
            Tokens.Type.Label.size,
            Tokens.Type.Code.weight,
            lineHeight = Tokens.Type.Label.size * Tokens.Type.Code.lineHeight,
            letterSpacing = TypeTracking.code,
        ).copy(fontFamily = PersonaFonts.mono, fontFeatureSettings = CodeFontFeatures),
    )

    val Brief = scale(
        display = PersonaFonts.manrope, text = PersonaFonts.manrope, numbers = PersonaFonts.manrope,
        largeTitle = TextStyle(fontFamily = PersonaFonts.manrope, fontSize = 26.sp, lineHeight = 34.sp, fontWeight = FontWeight.Bold, letterSpacing = TypeTracking.largeTitle),
        number = TextStyle(fontFamily = PersonaFonts.manrope, fontSize = 22.sp, lineHeight = 28.sp, fontWeight = FontWeight.SemiBold, letterSpacing = TypeTracking.number, fontFeatureSettings = TabularFigures),
        voice = TextStyle(fontFamily = PersonaFonts.manrope, fontSize = 28.sp, lineHeight = 38.sp, fontWeight = FontWeight.SemiBold, letterSpacing = TypeTracking.largeTitle),
        title = TextStyle(fontFamily = PersonaFonts.manrope, fontSize = 17.sp, lineHeight = 24.sp, fontWeight = FontWeight.SemiBold, letterSpacing = TypeTracking.title),
    )

    val Board = scale(
        display = FontFamily.Default, text = FontFamily.Default, numbers = PersonaFonts.barlow,
        largeTitle = TextStyle(fontSize = 22.sp, lineHeight = 28.sp, fontWeight = FontWeight.Bold, letterSpacing = TypeTracking.largeTitle),
        number = TextStyle(fontFamily = PersonaFonts.barlow, fontSize = 30.sp, lineHeight = 32.sp, fontWeight = FontWeight.SemiBold, letterSpacing = TypeTracking.number, fontFeatureSettings = TabularFigures),
        voice = TextStyle(fontSize = 15.sp, lineHeight = 22.sp, fontWeight = FontWeight.Medium, letterSpacing = TypeTracking.body),
        title = TextStyle(fontSize = 16.sp, lineHeight = 22.sp, fontWeight = FontWeight.SemiBold, letterSpacing = TypeTracking.title),
    ).let {
        // Field values (machine, folder, agent) and small numbers read like a printed strip.
        it.copy(micro = it.micro.copy(fontSize = 13.sp))
    }

    fun of(style: AppStyle) = when (style) {
        AppStyle.Glass -> Glass
        AppStyle.Brief -> Brief
        AppStyle.Board -> Board
    }
}
