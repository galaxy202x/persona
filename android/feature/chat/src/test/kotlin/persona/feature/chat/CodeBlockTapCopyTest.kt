package persona.feature.chat

import android.content.ClipData
import android.content.ClipboardManager
import android.content.Context
import androidx.compose.foundation.layout.Column
import androidx.compose.foundation.layout.width
import androidx.compose.runtime.CompositionLocalProvider
import androidx.compose.ui.Modifier
import androidx.compose.ui.geometry.Offset
import androidx.compose.ui.platform.LocalUriHandler
import androidx.compose.ui.platform.UriHandler
import androidx.compose.ui.test.click
import androidx.compose.ui.test.junit4.createComposeRule
import androidx.compose.ui.test.longClick
import androidx.compose.ui.test.onAllNodesWithText
import androidx.compose.ui.test.onNodeWithText
import androidx.compose.ui.test.performTouchInput
import androidx.compose.ui.test.swipeLeft
import androidx.compose.ui.unit.dp
import androidx.test.core.app.ApplicationProvider
import androidx.test.ext.junit.runners.AndroidJUnit4
import org.junit.Assert.assertEquals
import org.junit.Rule
import org.junit.Test
import org.junit.runner.RunWith
import org.robolectric.annotation.Config
import org.robolectric.annotation.GraphicsMode
import org.robolectric.annotation.Implementation
import org.robolectric.annotation.Implements
import persona.core.designsystem.LocalSelectionAbove
import persona.core.designsystem.PersonaTheme

/** A tap on a reply's code block copies the whole block as its Copy does (#34241); a drag, a long press, a link, or a
 *  message in Select keeps its own. */
@RunWith(AndroidJUnit4::class)
@GraphicsMode(GraphicsMode.Mode.NATIVE)
@Config(sdk = [35], qualifiers = "w400dp-h640dp-xxhdpi", shadows = [NoCodeBlockMagnifier::class])
class CodeBlockTapCopyTest {
    @get:Rule val rule = createComposeRule()

    private val clipboard: ClipboardManager
        get() = ApplicationProvider.getApplicationContext<Context>().getSystemService(ClipboardManager::class.java)

    private val clip: String? get() = clipboard.primaryClip?.getItemAt(0)?.text?.toString()

    private fun block(code: String, streaming: Boolean = false, selecting: Boolean = false, opened: MutableList<String> = mutableListOf()) {
        val uris = object : UriHandler { override fun openUri(uri: String) { opened += uri } }
        rule.setContent {
            PersonaTheme(darkTheme = false, reduceMotion = true) {
                CompositionLocalProvider(
                    LocalReplyStreaming provides streaming,
                    LocalSelectionAbove provides selecting,
                    LocalUriHandler provides uris,
                ) {
                    Column(Modifier.width(360.dp)) { CodeText(text = code, language = "sh", syntax = true, bar = true) }
                }
            }
        }
        rule.waitUntil(5_000) { rule.onAllNodesWithText(code.lineSequence().first(), substring = true).fetchSemanticsNodes().isNotEmpty() }
        clipboard.setPrimaryClip(ClipData.newPlainText("", "untouched"))
    }

    @Test fun aTapCopiesTheWholeBlock() {
        block("echo one\necho two")
        rule.onNodeWithText("echo one", substring = true).performTouchInput { click(Offset(40.dp.toPx(), centerY)) }
        rule.waitForIdle()
        assertEquals("echo one\necho two", clip)
    }

    @Test fun aTapWhileTheReplyStreamsCopiesWhatHasArrived() {
        block("echo one\necho two", streaming = true)
        rule.onNodeWithText("echo one", substring = true).performTouchInput { click(Offset(40.dp.toPx(), centerY)) }
        rule.waitForIdle()
        assertEquals("echo one\necho two", clip)
    }

    @Test fun aDragOrALongPressDoesNotCopy() {
        block("echo one\necho two")
        rule.onNodeWithText("echo one", substring = true).performTouchInput { swipeLeft() }
        rule.waitForIdle()
        assertEquals("untouched", clip)

        rule.onNodeWithText("echo one", substring = true).performTouchInput { longClick(Offset(40.dp.toPx(), centerY)) }
        rule.waitForIdle()
        assertEquals("untouched", clip)
    }

    @Test fun aLinkInTheBlockOpensInsteadOfCopying() {
        val opened = mutableListOf<String>()
        block("https://example.com/code/path", opened = opened)
        rule.onNodeWithText("https://example.com/code/path", substring = true).performTouchInput { click(Offset(40.dp.toPx(), centerY)) }
        rule.waitForIdle()
        assertEquals(listOf("https://example.com/code/path"), opened)
        assertEquals("untouched", clip)
    }

    @Test fun aMessageInSelectKeepsItsTaps() {
        block("echo one\necho two", selecting = true)
        rule.onNodeWithText("echo one", substring = true).performTouchInput { click(Offset(40.dp.toPx(), centerY)) }
        rule.waitForIdle()
        assertEquals("untouched", clip)
    }
}

/** Robolectric's [android.widget.Magnifier] has no surface and throws when a long press's magnifier is dismissed. */
@Implements(android.widget.Magnifier::class)
class NoCodeBlockMagnifier {
    @Implementation fun show(sourceCenterX: Float, sourceCenterY: Float, magnifierCenterX: Float, magnifierCenterY: Float) {}
    @Implementation fun dismiss() {}
    @Implementation fun update() {}
}
