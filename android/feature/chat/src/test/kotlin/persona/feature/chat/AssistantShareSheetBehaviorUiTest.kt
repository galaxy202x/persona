package persona.feature.chat

import androidx.activity.ComponentActivity
import androidx.compose.foundation.background
import androidx.compose.foundation.layout.Box
import androidx.compose.foundation.layout.fillMaxSize
import androidx.compose.runtime.remember
import androidx.compose.ui.Modifier
import androidx.compose.ui.test.*
import androidx.compose.ui.test.junit4.createAndroidComposeRule
import androidx.test.ext.junit.runners.AndroidJUnit4
import org.junit.Rule
import org.junit.Test
import org.junit.runner.RunWith
import org.robolectric.annotation.Config
import org.robolectric.annotation.GraphicsMode
import persona.core.contracts.SessionKey
import persona.core.contracts.api.ShareCatalog
import persona.core.contracts.api.ShareCatalogMessage
import persona.core.contracts.api.ShareMessage
import persona.core.contracts.api.SharePreview
import persona.core.contracts.api.ShareTargetKind
import persona.core.contracts.api.SharingSite
import persona.core.designsystem.AppStyle
import persona.core.designsystem.PersonaTheme

/**
 * Issue #24629 assistant-mode rendering: hidden work-details control, omitted-category breakdown,
 * automated-summary warning, empty-after-filter refusal, manager binding guidance, and Health
 * space source_unsupported handling.
 */
@RunWith(AndroidJUnit4::class)
@GraphicsMode(GraphicsMode.Mode.NATIVE)
@Config(sdk = [35], qualifiers = "en-w360dp-h780dp-xhdpi")
class AssistantShareSheetBehaviorUiTest {
    @get:Rule val rule = createAndroidComposeRule<ComponentActivity>()

    private fun readySite() = SharingSite(
        origin = "https://persona.example.com",
        source = SharingSite.SOURCE_DEFAULT,
        ready = true,
    )

    private fun happyCatalog(
        omissions: List<String> = emptyList(),
        counts: Map<String, Int> = emptyMap(),
        warning: Boolean = false,
    ) = ShareCatalog(
        canShare = true,
        canIncludeFuture = true,
        snapshotId = "snapshot",
        snapshotVersion = "v1",
        expiresAt = "2099-01-01T00:00:00Z",
        complete = true,
        totalMessages = 1,
        automatedSummaryWarning = warning,
        omissions = omissions,
        omissionCounts = counts,
        recentMessages = listOf(ShareMessage("m1", "assistant", "Summary")),
        messages = listOf(ShareCatalogMessage("m1", "assistant", "Summary", true)),
    )

    private fun render(api: ShareModelApi) {
        rule.setContent {
            PersonaTheme(style = AppStyle.Glass, darkTheme = false, reduceMotion = true) {
                Box(Modifier.fillMaxSize().background(PersonaTheme.palette.background)) {
                    AgentShareSheet(
                        SessionKey("machine", "assistant-session"),
                        remember { api },
                        onDismiss = {},
                        title = "Assistant conversation",
                    )
                }
            }
        }
    }

    @Test fun assistantModeHidesWorkDetailsSwitchButKeepsFutureSwitch() {
        val api = ShareModelApi().apply {
            targetKind = ShareTargetKind.Assistant
            liveShares = emptyList()
            siteResponse = readySite()
            catalogResponse = happyCatalog()
        }
        render(api)
        rule.onNodeWithTag("agent-share-form").assertExists()
        rule.onNodeWithTag("agent-share-tools-switch").assertDoesNotExist()
        rule.onNodeWithTag("agent-share-future-switch").assertExists()
    }

    @Test fun catalogRendersOmissionCategoriesWithCountsAndSummaryWarning() {
        val api = ShareModelApi().apply {
            targetKind = ShareTargetKind.Assistant
            liveShares = emptyList()
            siteResponse = readySite()
            catalogResponse = happyCatalog(
                omissions = listOf("tool_output", "context_snapshot"),
                counts = mapOf("tool_output" to 3, "context_snapshot" to 1),
                warning = true,
            )
        }
        render(api)
        rule.onNodeWithText("Tool calls, results, and intermediate work (3)", substring = true).assertExists()
        rule.onNodeWithText("Context snapshots and injected system context (1)", substring = true).assertExists()
        rule.onNodeWithText(
            "This is an automated scheduled summary and may include private facts",
            substring = true,
        ).assertExists()
    }

    @Test fun emptyAfterFilterCatalogShowsWhatIsHiddenAndNoCreateForm() {
        val api = ShareModelApi().apply {
            targetKind = ShareTargetKind.Assistant
            liveShares = emptyList()
            siteResponse = readySite()
            catalogResponse = ShareCatalog(
                canShare = false,
                reason = "empty_after_filter",
                omissions = listOf("tool_output"),
                omissionCounts = mapOf("tool_output" to 4),
            )
        }
        render(api)
        rule.onNodeWithTag("agent-share-need-empty").assertExists()
        rule.onNodeWithText("Nothing here can be shared yet").assertExists()
        rule.onNodeWithText("Tool calls, results, and intermediate work (4)", substring = true).assertExists()
        rule.onNodeWithTag("agent-share-form").assertDoesNotExist()
        rule.onNodeWithTag("agent-share-submit").assertDoesNotExist()
    }

    @Test fun managerOwnerUnboundShowsAdminBindingGuidance() {
        val api = ShareModelApi().apply {
            targetKind = ShareTargetKind.Assistant
            liveShares = emptyList()
            siteResponse = readySite()
            catalogResponse = ShareCatalog(canShare = false, reason = "manager_owner_unbound")
        }
        render(api)
        rule.onNodeWithTag("agent-share-need-assistant").assertExists()
        rule.onNodeWithText("Turn on sharing for this assistant").assertExists()
        rule.onNodeWithText("Server admin › Sharing", substring = true).assertExists()
        rule.onNodeWithTag("agent-share-form").assertDoesNotExist()
    }

    @Test fun healthSpaceSourceUnsupportedShowsPlainReason() {
        val api = ShareModelApi().apply {
            targetKind = ShareTargetKind.Assistant
            liveShares = emptyList()
            siteResponse = readySite()
            catalogResponse = ShareCatalog(canShare = false, reason = "source_unsupported")
        }
        render(api)
        rule.onNodeWithTag("agent-share-need-unsupported").assertExists()
        rule.onNodeWithText("This kind of conversation can't be shared.", substring = true).assertExists()
        rule.onNodeWithTag("agent-share-form").assertDoesNotExist()
    }

    @Test fun emptyAfterFilterPreviewShowsBreakdownAndDisablesCreate() {
        val api = ShareModelApi().apply {
            targetKind = ShareTargetKind.Assistant
            liveShares = emptyList()
            siteResponse = readySite()
            catalogResponse = happyCatalog()
            previewHandler = { _ ->
                SharePreview(
                    previewId = "preview-empty",
                    expiresAt = "2099-01-01T00:00:00Z",
                    policyVersion = 1,
                    canCreate = false,
                    reason = "empty_after_filter",
                    selectedCount = 0,
                    omittedCount = 4,
                    omissions = listOf("tool_output"),
                    omissionCounts = mapOf("tool_output" to 4),
                )
            }
        }
        render(api)
        rule.onNodeWithTag("agent-share-preview").assertExists().performClick()
        rule.waitForIdle()
        rule.onNodeWithTag("agent-share-full-preview").assertExists()
        rule.onNodeWithText("Nothing here can be shared yet").assertExists()
        rule.onNodeWithText("Tool calls, results, and intermediate work (4)", substring = true).assertExists()
        rule.onNodeWithTag("agent-share-preview-create").assertIsNotEnabled()
    }

    @Test fun automatedSummaryWarningAppearsInPreview() {
        val api = ShareModelApi().apply {
            targetKind = ShareTargetKind.Assistant
            liveShares = emptyList()
            siteResponse = readySite()
            catalogResponse = happyCatalog(warning = false)
            previewHandler = { _ ->
                SharePreview(
                    previewId = "preview",
                    expiresAt = "2099-01-01T00:00:00Z",
                    policyVersion = 1,
                    canCreate = true,
                    selectedCount = 1,
                    omittedCount = 0,
                    automatedSummaryWarning = true,
                )
            }
        }
        render(api)
        rule.onNodeWithTag("agent-share-preview").assertExists().performClick()
        rule.waitForIdle()
        rule.onNodeWithTag("agent-share-full-preview").assertExists()
        rule.onNodeWithText(
            "This is an automated scheduled summary and may include private facts",
            substring = true,
        ).assertExists()
    }
}
