package persona.feature.chat

import kotlinx.coroutines.test.runCurrent
import kotlinx.coroutines.test.runTest
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertTrue
import org.junit.Test
import persona.core.contracts.SessionKey
import persona.core.contracts.api.AgentShares
import persona.core.contracts.api.ShareCatalog
import persona.core.contracts.api.SharePreview
import persona.core.contracts.api.ShareTargetKind
import persona.core.contracts.api.SharingSite

/**
 * Issue #24629: Persona assistant conversation sharing is routed to the assistant endpoints and,
 * unlike Agent sessions, never exposes or enables "Include work details" (show_tools).
 * These are fast JVM state tests; rendering is covered by AssistantShareSheetBehaviorUiTest.
 */
class AssistantShareBehaviorTest {
    private fun readySite() = SharingSite(
        origin = "https://persona.example.com",
        source = SharingSite.SOURCE_DEFAULT,
        ready = true,
        http = false,
    )

    private fun assistantApi(block: ShareModelApi.() -> Unit = {}) = ShareModelApi().apply {
        targetKind = ShareTargetKind.Assistant
        liveShares = emptyList()
        siteResponse = readySite()
        block()
    }

    @Test fun assistantToggleToolsIsIgnoredAndPreviewAndCreateAlwaysSendShowToolsFalse() = runTest {
        val api = assistantApi()
        val model = AgentShareModel(api, SessionKey("machine", "assistant-session"), this)
        model.open()
        runCurrent()
        assertTrue(model.canCreate)

        model.toggleTools(true)
        assertFalse(model.showTools)

        model.preparePreview()
        runCurrent()
        val preview = api.previewRequests.single()
        assertFalse("assistant preview must always send show_tools=false", preview.showTools)

        model.save()
        runCurrent()
        val created = requireNotNull(api.createRequest)
        assertFalse("assistant create must always send show_tools=false", created.showTools)
        model.close()
    }

    @Test fun assistantShareEntryKeepsFutureToggleButHidesWorkDetails() = runTest {
        val api = assistantApi()
        val model = AgentShareModel(api, SessionKey("machine", "assistant-session"), this)
        model.open()
        runCurrent()
        // The policy state is assistant-specific; the model still allows future inclusion.
        model.toggleFuture(true)
        model.save()
        runCurrent()
        assertTrue(requireNotNull(api.createRequest).includeFuture)
        model.close()
    }

    @Test fun prerequisiteCodesMapToPlainLanguageAssistantStates() {
        assertEquals(ShareMissingCode.Assistant, missingForCode("manager_owner_unbound").code)
        assertEquals(ShareMissingCode.Empty, missingForCode("empty_after_filter").code)
        assertEquals(ShareMissingCode.Unsupported, missingForCode("source_unsupported").code)
        assertEquals("source_unsupported", missingForCode("source_unsupported").reason)
        assertEquals(ShareMissingCode.Unsupported, missingForCode("conversation_cleared").code)
        assertEquals("conversation_cleared", missingForCode("conversation_cleared").reason)
        assertEquals(ShareMissingCode.Unsupported, missingForCode("conversation_archived").code)
        assertEquals("conversation_archived", missingForCode("conversation_archived").reason)
    }

    @Test fun emptyAfterFilterCatalogHidesFormAndBlocksCreate() = runTest {
        val api = assistantApi {
            catalogResponse = ShareCatalog(
                canShare = false,
                reason = "empty_after_filter",
                omissions = listOf("tool_output", "context_snapshot"),
                omissionCounts = mapOf("tool_output" to 3, "context_snapshot" to 1),
            )
        }
        val model = AgentShareModel(api, SessionKey("machine", "assistant-session"), this)
        model.open()
        runCurrent()

        assertFalse(model.canCreate)
        assertFalse(model.showForm)
        assertTrue(model.missing.any { it.code == ShareMissingCode.Empty })
        assertEquals(listOf("tool_output", "context_snapshot"), model.catalog?.omissions)
        assertEquals(3, model.catalog?.omissionCounts?.get("tool_output"))
        model.close()
    }

    @Test fun emptyAfterFilterPreviewBlocksSave() = runTest {
        val api = assistantApi {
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
        val model = AgentShareModel(api, SessionKey("machine", "assistant-session"), this)
        model.open()
        runCurrent()
        assertTrue(model.canCreate)

        model.preparePreview()
        runCurrent()

        assertEquals(ShareBlocker.Empty, model.blocker)
        assertFalse(model.canSave)
        model.close()
    }

    @Test fun automatedSummaryWarningIsCarriedByCatalogAndPreview() = runTest {
        val api = assistantApi {
            catalogResponse = ShareCatalog(
                canShare = true,
                canIncludeFuture = true,
                snapshotId = "snapshot",
                snapshotVersion = "v1",
                expiresAt = "2099-01-01T00:00:00Z",
                complete = true,
                automatedSummaryWarning = true,
            )
            previewHandler = { request ->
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
        val model = AgentShareModel(api, SessionKey("machine", "assistant-session"), this)
        model.open()
        runCurrent()
        assertTrue(requireNotNull(model.catalog).automatedSummaryWarning)

        model.preparePreview()
        runCurrent()
        assertTrue(requireNotNull(model.preview).automatedSummaryWarning)
        model.close()
    }

    @Test fun agentKindStillAllowsShowTools() = runTest {
        val api = ShareModelApi().apply {
            liveShares = emptyList()
            siteResponse = readySite()
        }
        assertEquals(ShareTargetKind.Agent, api.targetKind)
        val model = AgentShareModel(api, SessionKey("machine", "agent-session"), this)
        model.open()
        runCurrent()
        model.toggleTools(true)
        assertTrue(model.showTools)
        model.save()
        runCurrent()
        assertTrue(requireNotNull(api.createRequest).showTools)
        model.close()
    }
}
