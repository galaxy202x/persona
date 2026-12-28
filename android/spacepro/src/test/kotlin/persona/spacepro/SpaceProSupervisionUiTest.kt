package persona.spacepro

import android.content.ComponentName
import androidx.activity.ComponentActivity
import androidx.compose.foundation.layout.fillMaxSize
import androidx.compose.runtime.CompositionLocalProvider
import androidx.compose.ui.Modifier
import androidx.compose.ui.test.assertCountEquals
import androidx.compose.ui.test.assertIsDisplayed
import androidx.compose.ui.test.junit4.createComposeRule
import androidx.compose.ui.test.onAllNodesWithText
import androidx.compose.ui.test.onNodeWithText
import org.junit.Rule
import org.junit.Test
import org.junit.runner.RunWith
import org.robolectric.RobolectricTestRunner
import org.robolectric.RuntimeEnvironment
import org.robolectric.Shadows
import org.robolectric.annotation.Config
import org.robolectric.annotation.GraphicsMode
import persona.core.contracts.Item
import persona.core.contracts.MessageSource
import persona.core.contracts.Session
import persona.spacepro.state.SpatialParityCodecs
import persona.spacepro.state.SpatialUiState
import persona.spacepro.state.projectTranscriptRows
import persona.spacepro.ui.ConversationPane
import persona.spacepro.ui.LocalSpatialReduceMotion
import persona.spacepro.ui.SpatialTranscriptInspectorBody

@RunWith(RobolectricTestRunner::class)
@Config(sdk = [35], qualifiers = "en-w960dp-h720dp-xhdpi", application = android.app.Application::class)
@GraphicsMode(GraphicsMode.Mode.NATIVE)
class SpaceProSupervisionUiTest {
    init {
        val app = RuntimeEnvironment.getApplication()
        Shadows.shadowOf(app.packageManager).addActivityIfNotPresent(ComponentName(app, ComponentActivity::class.java))
    }

    @get:Rule
    val rule = createComposeRule()

    private val ownerPresentWakeBody =
        "📋 督办：用户已经在线或刚发来消息\n（这是 Persona 的督办消息，不是用户发的。）\n" + // i18n-ignore: canonical owner-present wake template
            "<persona-supervision level=\"triage\" />\n" +
            "你之前发起的「Approve signing」操作卡片在用户未查看时已过期，用户现在已出现，请立即当场重新发卡让用户处理。" // i18n-ignore: canonical owner-present wake template

    @Test
    fun conversationPaneShowsLocalizedSupervisionNoticeForOwnerPresentWakeWithoutLeakingPrompt() {
        val session = Session(
            machineId = "mac-studio",
            sessionId = "supervisor-1",
            title = "Supervisor",
            status = "done",
        )
        val ordinaryWake = Item(
            id = "wake-1",
            seq = 1,
            role = "user",
            kind = "text",
            text = ownerPresentWakeBody,
            source = MessageSource("supervision"),
        )
        val relayWake = Item(
            id = "wake-2",
            seq = 2,
            role = "user",
            kind = "text",
            text = ownerPresentWakeBody,
            clientMsgId = "segment-once:relay-owner-2",
            source = MessageSource("supervision"),
        )
        val rawLegacyWake = Item(
            id = "wake-legacy-raw",
            seq = 3,
            role = "user",
            kind = "text",
            text = "<persona-context kind=\"message-source\">{\"kind\":\"supervision\"}</persona-context>\n$ownerPresentWakeBody",
        )
        val reply = Item(
            id = "reply-4",
            seq = 4,
            role = "assistant",
            kind = "text",
            text = "Re-issuing approval card.",
        )
        // Intentionally pass raw un-merged items (including legacy envelope) directly into ConversationPane.
        val items = listOf(ordinaryWake, relayWake, rawLegacyWake, reply)
        val state = SpatialUiState(itemsBySession = mapOf(session.key to items))

        rule.setContent {
            CompositionLocalProvider(LocalSpatialReduceMotion provides true) {
                ConversationPane(
                    session = session,
                    state = state,
                    composerPlaceholder = "Message",
                    onUpdateDraft = { _, _ -> },
                    onSendMessage = { _, _, _, _ -> },
                    onToggleToolGroup = {},
                )
            }
        }

        rule.onAllNodesWithText("Supervision").assertCountEquals(3)
        rule.onNodeWithText("Re-issuing approval card.").assertIsDisplayed()
        rule.onAllNodesWithText("persona-supervision", substring = true).assertCountEquals(0)
        rule.onAllNodesWithText("重新发卡", substring = true).assertCountEquals(0) // i18n-ignore: canonical template guard
    }

    @Test
    fun transcriptInspectorShowsSupervisionNoticeWithoutYouAttributionWhileKeepingOwnerQuote() {
        val session = Session(
            machineId = "mac-studio",
            sessionId = "supervisor-2",
            title = "Supervisor",
            status = "done",
        )
        val relayWake = Item(
            id = "wake-relay",
            seq = 1,
            role = "user",
            kind = "text",
            text = ownerPresentWakeBody,
            clientMsgId = "segment-once:relay-owner-3",
            source = MessageSource("supervision"),
        )
        val ownerQuote = Item(
            id = "owner-quote",
            seq = 2,
            role = "user",
            kind = "text",
            text = "Quoted note: please keep my own words visible",
            clientMsgId = "local-owner-1",
        )
        val items = SpatialParityCodecs.mergeSessionItems(emptyList(), listOf(relayWake, ownerQuote))
        val rows = projectTranscriptRows(items, emptyList())

        rule.setContent {
            CompositionLocalProvider(LocalSpatialReduceMotion provides true) {
                SpatialTranscriptInspectorBody(
                    sessionKey = session.key,
                    hubGeneration = 1L,
                    session = session,
                    speakerLabel = "Persona",
                    canSend = true,
                    rawItems = items,
                    committedRows = rows,
                    itemsLoad = null,
                    hasLocalSending = false,
                    hasLocalQueued = false,
                    mutationState = null,
                    onInsertQuoteToDraft = null,
                    onLoadOlderTranscript = null,
                    mutationActions = null,
                    modifier = Modifier.fillMaxSize(),
                )
            }
        }

        rule.onNodeWithText("Supervision").assertIsDisplayed()
        // Only the owner-authored quote row should carry the "You" author header.
        rule.onAllNodesWithText("You").assertCountEquals(1)
        rule.onNodeWithText("Quoted note: please keep my own words visible").assertIsDisplayed()
        rule.onAllNodesWithText("persona-supervision", substring = true).assertCountEquals(0)
        rule.onAllNodesWithText("重新发卡", substring = true).assertCountEquals(0) // i18n-ignore: canonical template guard
    }
}
