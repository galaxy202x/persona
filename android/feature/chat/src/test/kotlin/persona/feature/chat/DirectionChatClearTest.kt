package persona.feature.chat

import androidx.activity.ComponentActivity
import androidx.compose.runtime.CompositionLocalProvider
import androidx.compose.ui.test.assertCountEquals
import androidx.compose.ui.test.junit4.createAndroidComposeRule
import androidx.compose.ui.test.onAllNodesWithText
import androidx.compose.ui.test.onNodeWithContentDescription
import androidx.compose.ui.test.onNodeWithText
import androidx.compose.ui.test.performClick
import androidx.compose.ui.text.TextRange
import androidx.compose.ui.text.input.TextFieldValue
import androidx.test.ext.junit.runners.AndroidJUnit4
import org.junit.Assert.assertEquals
import org.junit.Assert.assertTrue
import org.junit.Rule
import org.junit.Test
import org.junit.runner.RunWith
import org.robolectric.annotation.Config
import persona.core.contracts.SessionKey
import persona.core.designsystem.PersonaTheme

@RunWith(AndroidJUnit4::class)
@Config(sdk = [35], qualifiers = "en-w400dp-h900dp-xhdpi")
class DirectionChatClearTest {
    @get:Rule val rule = createAndroidComposeRule<ComponentActivity>()
    private val state = ChatComposerState()
    private var mainClears = 0
    private var directionClears = 0
    private var sent = 0

    private fun mount(
        mainClear: MainChatClear? = null,
        directionClear: DirectionChatClear? = null,
        assistant: Boolean = true,
        canClear: Boolean = false,
    ) {
        rule.setContent {
            PersonaTheme(reduceMotion = true) {
                CompositionLocalProvider(
                    LocalMainChatClear provides mainClear,
                    LocalDirectionChatClear provides directionClear,
                ) {
                    ChatComposer(
                        session = SessionKey("mac", "dir-1"),
                        state = state,
                        working = false,
                        sending = false,
                        canClear = canClear,
                        service = null,
                        onSend = { sent++ },
                        onCommand = {},
                        onNotice = {},
                        assistantChat = assistant,
                    )
                }
            }
        }
    }

    private fun type(text: String) = rule.runOnIdle { state.value = TextFieldValue(text, TextRange(text.length)) }

    @Test fun directionChatInterceptsBareClearAndShowsDirectionSlashItem() {
        mount(directionClear = DirectionChatClear(isOffered = { true }) { directionClears++ })
        type("/cl")
        rule.onNodeWithText("Start fresh in this direction").assertExists()
        rule.onNodeWithText("/clear").performClick()
        rule.runOnIdle {
            assertEquals(1, directionClears)
            assertEquals(0, sent)
            assertEquals("", state.value.text)
        }

        type("/clear")
        rule.onNodeWithContentDescription("Send").performClick()
        rule.runOnIdle {
            assertEquals(2, directionClears)
            assertEquals(0, sent)
            assertEquals("", state.value.text)
        }
    }

    @Test fun directionChatSendsExtraTextNormallyAndDoesNotLeakClearWhileBusy() {
        var busy = false
        mount(directionClear = DirectionChatClear(isOffered = { true }, isBusy = { busy }) { directionClears++ })
        type("/clear this note")
        rule.onNodeWithContentDescription("Send").performClick()
        rule.runOnIdle {
            assertEquals(0, directionClears)
            assertEquals(1, sent)
        }

        busy = true
        type("/clear")
        rule.onNodeWithContentDescription("Send").performClick()
        rule.runOnIdle {
            assertEquals(0, directionClears)
            assertEquals(1, sent)
            assertEquals("/clear", state.value.text)
        }
    }

    @Test fun dispatchComposerSendRoutesMainDirectionRegularAndAgentDistinctly() {
        val main = MainChatClear { mainClears++ }
        val direction = DirectionChatClear(isOffered = { true }) { directionClears++ }

        state.value = TextFieldValue("/clear")
        dispatchComposerSend(state, extraContent = false, mainClear = main, onPermissions = null, directionClear = direction) { sent++ }
        assertEquals(1, mainClears)
        assertEquals(0, directionClears)
        assertEquals(0, sent)
        assertEquals("", state.value.text)

        state.value = TextFieldValue("/clear")
        dispatchComposerSend(state, extraContent = false, mainClear = null, onPermissions = null, directionClear = direction) { sent++ }
        assertEquals(1, mainClears)
        assertEquals(1, directionClears)
        assertEquals(0, sent)
        assertEquals("", state.value.text)

        state.value = TextFieldValue("/clear")
        dispatchComposerSend(state, extraContent = true, mainClear = null, onPermissions = null, directionClear = direction) { sent++ }
        assertEquals(1, directionClears)
        assertEquals(1, sent)

        val unoffered = DirectionChatClear(isOffered = { false }, isBusy = { false }, isChecking = { false }) { directionClears++ }
        state.value = TextFieldValue("/clear")
        dispatchComposerSend(state, extraContent = false, mainClear = null, onPermissions = null, directionClear = unoffered) { sent++ }
        assertEquals(1, directionClears)
        assertEquals(2, sent)
    }

    @Test fun unofferedDirectionAndRegularAgentDoNotRouteToDirectionClear() {
        mount(
            directionClear = DirectionChatClear(isOffered = { false }, isBusy = { false }, isChecking = { false }) { directionClears++ },
            assistant = true,
        )
        type("/")
        rule.onAllNodesWithText("/clear").assertCountEquals(0)
        type("/clear")
        rule.onNodeWithContentDescription("Send").performClick()
        rule.runOnIdle {
            assertEquals(0, directionClears)
            assertEquals(1, sent)
        }
    }

    @Test fun regularAgentSessionKeepsAgentSlashCommandsAndQuickMessages() {
        mount(mainClear = null, directionClear = null, assistant = false, canClear = true)
        type("/cl")
        rule.onNodeWithText("Clear the context and start a new session").assertExists()
        rule.onNodeWithText("/clear").performClick()
        rule.onNodeWithText("Clear context?").assertExists()
        assertTrue(directionClears == 0 && mainClears == 0 && sent == 0)
    }
}
