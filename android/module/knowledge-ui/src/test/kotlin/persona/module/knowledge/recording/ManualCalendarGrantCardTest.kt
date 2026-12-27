package persona.module.knowledge.recording

import android.content.ClipboardManager
import android.content.Context
import androidx.activity.ComponentActivity
import androidx.compose.runtime.CompositionLocalProvider
import androidx.compose.runtime.MutableState
import androidx.compose.runtime.mutableStateOf
import androidx.compose.ui.semantics.SemanticsProperties
import androidx.compose.ui.semantics.getOrNull
import androidx.compose.ui.test.assertIsDisplayed
import androidx.compose.ui.test.hasTestTag
import androidx.compose.ui.test.junit4.createAndroidComposeRule
import androidx.compose.ui.test.onNodeWithTag
import androidx.compose.ui.test.onNodeWithText
import androidx.compose.ui.test.onRoot
import androidx.compose.ui.test.performClick
import androidx.test.ext.junit.runners.AndroidJUnit4
import org.junit.Assert.assertEquals
import org.junit.Assert.assertNull
import org.junit.Assert.assertTrue
import org.junit.Rule
import org.junit.Test
import org.junit.runner.RunWith
import org.robolectric.annotation.Config
import org.robolectric.annotation.GraphicsMode
import persona.core.designsystem.AppFeedback
import persona.core.designsystem.AppStyle
import persona.core.designsystem.FeedbackStyle
import persona.core.designsystem.LocalAppFeedback
import persona.core.designsystem.PersonaTheme

@RunWith(AndroidJUnit4::class)
@GraphicsMode(GraphicsMode.Mode.NATIVE)
class ManualCalendarGrantCardTest {

    @get:Rule val rule = createAndroidComposeRule<ComponentActivity>()

    private class RecordingFeedback : AppFeedback {
        val messages = mutableListOf<String>()
        override fun failure(error: Throwable, operation: Boolean): Boolean = false
        override fun notice(message: String): Boolean {
            messages += message
            return true
        }
        override fun notice(message: String, style: FeedbackStyle): Boolean {
            messages += message
            return true
        }
    }

    private fun grant(redirect: String? = "https://hub.example/lark-oauth") = ManualCalendarGrant(
        message = null,
        redirectUri = redirect,
        consoleUrl = "https://console.example",
        authorizeUrl = "https://auth.example?state=one-time",
        expiresAtMillis = 1_000_000_000_000L,
    )

    private fun renderCard(
        feedback: AppFeedback? = null,
        redirect: String? = "https://hub.example/lark-oauth",
        redirectState: MutableState<String?>? = null,
    ) {
        rule.setContent {
            val redirectUri = redirectState?.value ?: redirect
            PersonaTheme(darkTheme = false, reduceMotion = true, style = AppStyle.Glass) {
                if (feedback != null) {
                    CompositionLocalProvider(LocalAppFeedback provides feedback) {
                        ManualCalendarGrantCard(
                            grant = grant(redirectUri),
                            providerName = "Feishu",
                            busy = false,
                            failed = false,
                            onOpenConsole = {},
                            onContinue = {},
                            testTagPrefix = "card",
                        )
                    }
                } else {
                    ManualCalendarGrantCard(
                        grant = grant(redirectUri),
                        providerName = "Feishu",
                        busy = false,
                        failed = false,
                        onOpenConsole = {},
                        onContinue = {},
                        testTagPrefix = "card",
                    )
                }
            }
        }
    }

    /**
     * Test tags in the semantics tree's collection order, which mirrors the laid-out order.
     */
    private fun actionTagsInTreeOrder(): List<String> =
        rule.onAllNodes(
            hasTestTag("card-console").or(hasTestTag("card-continue")),
            useUnmergedTree = true,
        )
            .fetchSemanticsNodes()
            .map { it.config.getOrNull(SemanticsProperties.TestTag) ?: "<missing-tag>" }

    /**
     * The explicit `traversalIndex` TalkBack uses inside the actions' traversal group. The JVM semantics collection
     * follows layout order, but the accessibility service sorts by these indices, so their relative order is the
     * contract that must match the visual order.
     */
    private fun traversalIndex(tag: String): Float =
        rule.onNodeWithTag(tag, useUnmergedTree = true)
            .fetchSemanticsNode()
            .config.getOrNull(SemanticsProperties.TraversalIndex)
            ?: error("Missing traversalIndex on $tag")

    private fun assertActionsInTraversalGroup() {
        var groups = 0
        fun walk(node: androidx.compose.ui.semantics.SemanticsNode) {
            if (node.config.getOrNull(SemanticsProperties.IsTraversalGroup) == true) groups += 1
            node.children.forEach(::walk)
        }
        walk(rule.onRoot(useUnmergedTree = true).fetchSemanticsNode())
        assertTrue("grant actions must be wrapped in a traversal group", groups > 0)
    }

    private data class Bounds(
        val left: Float,
        val top: Float,
        val right: Float,
        val bottom: Float,
        val width: Float,
    )

    private fun bounds(tag: String): Bounds {
        val rect = rule.onNodeWithTag(tag).fetchSemanticsNode().boundsInRoot
        return Bounds(
            rect.left.toFloat(),
            rect.top.toFloat(),
            rect.right.toFloat(),
            rect.bottom.toFloat(),
            rect.width.toFloat(),
        )
    }

    @Test
    @Config(sdk = [35], qualifiers = "en-w360dp-h780dp-xhdpi")
    fun copyCallbackAddressWritesClipboardAndShowsCopied() {
        renderCard()
        rule.onNodeWithTag("card-copy").assertIsDisplayed().performClick()
        rule.waitForIdle()

        val clipboard = rule.activity.getSystemService(Context.CLIPBOARD_SERVICE) as ClipboardManager
        assertEquals(
            "https://hub.example/lark-oauth",
            clipboard.primaryClip?.getItemAt(0)?.text?.toString(),
        )
        rule.onNodeWithText("Copied").assertIsDisplayed()
    }

    @Test
    @Config(sdk = [35], qualifiers = "en-w360dp-h780dp-xhdpi")
    fun oversizedCallbackAddressIsRefusedBySharedActionAndReportsFailure() {
        val feedback = RecordingFeedback()
        // Longer than the shared clipboard guard, so rememberCopy refuses before touching the clipboard.
        val oversized = "https://example.com/" + "a".repeat(263_000)
        renderCard(feedback = feedback, redirect = oversized)

        rule.onNodeWithTag("card-copy").assertIsDisplayed().performClick()
        rule.waitForIdle()

        assertTrue(feedback.messages.any { it.contains("too large", ignoreCase = true) })
        rule.onNodeWithText("Copied").assertDoesNotExist()
        val clipboard = rule.activity.getSystemService(Context.CLIPBOARD_SERVICE) as ClipboardManager
        assertNull(clipboard.primaryClip)
    }

    @Test
    @Config(sdk = [35], qualifiers = "en-w360dp-h780dp-xhdpi")
    fun laterCopyFailureClearsCopiedStateAndReportsFailure() {
        val feedback = RecordingFeedback()
        // Recomposing with an oversized address turns the second copy attempt into a refusal while the first
        // "Copied" confirmation is still on screen (within the two-second window).
        val redirectState = mutableStateOf<String?>("https://hub.example/lark-oauth")
        renderCard(feedback = feedback, redirectState = redirectState)

        rule.onNodeWithTag("card-copy").assertIsDisplayed().performClick()
        rule.waitForIdle()
        rule.onNodeWithText("Copied").assertIsDisplayed()

        redirectState.value = "https://example.com/" + "a".repeat(263_000)
        rule.waitForIdle()
        rule.onNodeWithTag("card-copy").assertIsDisplayed().performClick()
        rule.waitForIdle()

        // The stale success label must be cleared immediately, not left until the original timer elapses.
        rule.onNodeWithText("Copied").assertDoesNotExist()
        assertTrue(feedback.messages.any { it.contains("too large", ignoreCase = true) })
        // A refused attempt must not overwrite the clip written by the first successful copy.
        val clipboard = rule.activity.getSystemService(Context.CLIPBOARD_SERVICE) as ClipboardManager
        assertEquals(
            "https://hub.example/lark-oauth",
            clipboard.primaryClip?.getItemAt(0)?.text?.toString(),
        )
    }

    @Test
    @Config(sdk = [35], qualifiers = "en-w720dp-h780dp-xhdpi")
    fun actionsStaySideBySideWhenBothLabelsFit() {
        renderCard()
        val consoleBounds = bounds("card-console")
        val continueBounds = bounds("card-continue")

        assertTrue(
            "console should lead the continue button on one row: $consoleBounds vs $continueBounds",
            consoleBounds.right <= continueBounds.left + 1f,
        )
        assertEquals(
            "buttons share one row",
            consoleBounds.top,
            continueBounds.top,
            8f,
        )
        // TalkBack reads the secondary action first on the wide row, matching left-to-right placement.
        assertEquals(listOf("card-console", "card-continue"), actionTagsInTreeOrder())
        assertActionsInTraversalGroup()
        assertTrue(
            "console should precede continue in TalkBack order on the row",
            traversalIndex("card-console") < traversalIndex("card-continue"),
        )
        rule.onNodeWithText("Open developer console").assertIsDisplayed()
        rule.onNodeWithText("Feishu to authorize", substring = true).assertIsDisplayed()
    }

    @Test
    @Config(sdk = [35], qualifiers = "en-w360dp-h1400dp-xhdpi")
    fun actionsStackVerticallyOnNarrowScreenAndSpanTheWidth() {
        renderCard()
        val consoleBounds = bounds("card-console")
        val continueBounds = bounds("card-continue")

        // DESIGN_SYSTEM.md 1.2 rule 3: when stacked, the primary action (Continue) comes first, above console.
        assertTrue(
            "continue should stack above the console button: $continueBounds vs $consoleBounds",
            continueBounds.bottom <= consoleBounds.top + 1f,
        )
        // Stacked buttons each span the card's content width instead of being clipped.
        assertEquals(continueBounds.width, consoleBounds.width, 2f)
        assertEquals(continueBounds.left, consoleBounds.left, 2f)
        assertEquals(continueBounds.right, consoleBounds.right, 2f)
        // TalkBack traversal must follow the same primary-first order as the visual stack.
        assertEquals(listOf("card-continue", "card-console"), actionTagsInTreeOrder())
        assertActionsInTraversalGroup()
        assertTrue(
            "continue should precede console in TalkBack order when stacked",
            traversalIndex("card-continue") < traversalIndex("card-console"),
        )
        rule.onNodeWithText("Open developer console").assertIsDisplayed()
        rule.onNodeWithText("Feishu to authorize", substring = true).assertIsDisplayed()
    }

    @Test
    @Config(sdk = [35], qualifiers = "en-w360dp-h1400dp-xhdpi", fontScale = 2f)
    fun actionsStackVerticallyAtLargeFontScale() {
        renderCard()
        val consoleBounds = bounds("card-console")
        val continueBounds = bounds("card-continue")

        assertTrue(
            "continue should stack above the console button at large font: $continueBounds vs $consoleBounds",
            continueBounds.bottom <= consoleBounds.top + 1f,
        )
        assertEquals(continueBounds.width, consoleBounds.width, 2f)
        // Accessibility traversal must follow the same primary-first order as the visual stack.
        assertEquals(listOf("card-continue", "card-console"), actionTagsInTreeOrder())
        assertActionsInTraversalGroup()
        assertTrue(
            "continue should precede console in TalkBack order at large font",
            traversalIndex("card-continue") < traversalIndex("card-console"),
        )
        rule.onNodeWithText("Open developer console").assertIsDisplayed()
        rule.onNodeWithText("Feishu to authorize", substring = true).assertIsDisplayed()
    }
}
