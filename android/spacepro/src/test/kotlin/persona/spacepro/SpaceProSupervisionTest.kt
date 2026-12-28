package persona.spacepro

import java.io.File
import kotlinx.serialization.json.jsonArray
import kotlinx.serialization.json.jsonObject
import kotlinx.serialization.json.jsonPrimitive
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertTrue
import org.junit.Test
import persona.core.contracts.ImagePayload
import persona.core.contracts.Injected
import persona.core.contracts.Item
import persona.core.contracts.JsonCodec
import persona.core.contracts.MessageSource
import persona.spacepro.state.OptimisticMessage
import persona.spacepro.state.OptimisticStatus
import persona.spacepro.state.SpatialParityCodecs
import persona.spacepro.state.SpatialTranscriptActionsModel
import persona.spacepro.state.SpatialTranscriptActionsModel.searchableSlicesForRows
import persona.spacepro.state.SpatialTranscriptExportMeta
import persona.spacepro.state.SpatialTranscriptExportWords
import persona.spacepro.state.TranscriptRow
import persona.spacepro.state.projectTranscriptRows
import persona.spacepro.ui.TimelineListItem
import persona.spacepro.ui.TranscriptRowTextStabilizer
import persona.spacepro.ui.flattenTimelineItems

class SpaceProSupervisionTest {
    private val supervision = run {
        val fixture = generateSequence(File("").absoluteFile) { it.parentFile }
            .map { File(it, "spec/fixtures/chat-search/cases.json") }.first { it.isFile }
        val cases = JsonCodec.parseToJsonElement(fixture.readText()).jsonObject.getValue("cases").jsonArray
        val case = cases.single { it.jsonObject.getValue("name").jsonPrimitive.content == "injected_supervision" }
        JsonCodec.decodeFromJsonElement(Item.serializer(), case.jsonObject.getValue("item"))
    }

    @Test fun injectedSupervisionShowsOnlyTheEventLineBetweenOwnerAndReply() {
        val owner = Item("owner", 8, role = "user", kind = "text", text = "Check the agenda")
        val reply = Item("reply", 10, role = "assistant", kind = "text", text = "No events")
        val rows = projectTranscriptRows(listOf(owner, supervision, reply), emptyList())
        assertEquals(listOf(owner.id, supervision.id, reply.id), rows.map { it.stableId })
        assertEquals(listOf(owner.text, supervision.injected!!.line, reply.text),
            searchableSlicesForRows(rows).map { it.searchableText })
        val messages = rows.filterIsInstance<TranscriptRow.MessageRow>()
        assertEquals(listOf(owner.id, reply.id), messages.map { it.stableId })
        assertTrue(messages.first().isUser)
        assertFalse(messages.last().isUser)
        val timeline = flattenTimelineItems(rows).items
        assertEquals(rows.map { it.stableId }, timeline.map { it.key })
        assertFalse(timeline[1] is TimelineListItem.MessageSlice)
    }

    @Test fun missingLineNeverExposesThePromptOrMergesWorkAcrossTheEvent() {
        val call = Item("before", 8, role = "assistant", kind = "tool_use", toolName = "Calendar")
        val after = call.copy(id = "after", seq = 10)
        val event = supervision.copy(injected = Injected("system", "supervise", level = "user"))
        val rows = projectTranscriptRows(listOf(call, event, after), emptyList())
        assertEquals(listOf("tools-before", event.id, "tools-after"), rows.map { it.stableId })
        assertEquals(listOf(1, 1), rows.filterIsInstance<TranscriptRow.ToolGroupRow>().map { it.stepCount })
        assertTrue(rows.none { it is TranscriptRow.MessageRow })
        assertTrue(searchableSlicesForRows(rows).none { it.stableId == event.id })
    }

    @Test fun legacySupervisionAndAnOwnerPastingTheSameWordsStayDistinct() {
        val raw = "📋 督办：你派出去的任务有 2 个要你处理\n（这是 Persona 的督办消息）\n<persona-supervision level=\"triage\" />" // i18n-ignore: legacy hub template
        val legacy = Item("event", 1, role = "user", kind = "text", text = raw)
        val owner = legacy.copy(id = "owner", seq = 2, clientMsgId = "local")
        val history = SpatialParityCodecs.mergeSessionItems(emptyList(), listOf(legacy))
        val items = SpatialParityCodecs.mergeSessionItems(history, listOf(owner))
        val rows = projectTranscriptRows(items, emptyList())
        val message = rows.filterIsInstance<TranscriptRow.MessageRow>().single()
        assertTrue(message.isUser)
        assertEquals(owner.id, message.stableId)
        assertEquals(raw, message.text)
        assertEquals("督办：2 个派出去的任务要处理", searchableSlicesForRows(rows).first().searchableText) // i18n-ignore: legacy hub line

        // The hub can identify the same expanded item as our own send on a later summary page.
        val echo = legacy.copy(text = raw.take(10), fullSize = raw.length, clientMsgId = "mine")
        val replay = SpatialParityCodecs.mergeSessionItems(history, listOf(echo))
        val pending = OptimisticMessage("mine", raw, OptimisticStatus.Sending)
        val restored = projectTranscriptRows(replay, listOf(pending)).single() as TranscriptRow.MessageRow
        assertEquals(legacy.id, restored.stableId)
        assertTrue(restored.isUser)
        assertEquals(raw, restored.text)
    }

    @Test fun supervisionMarkersInTheDisplayLineAreRemovedWithoutDroppingTheWordsAroundThem() {
        val line = "Before<persona-supervision-round /> and <persona-supervision level=\"triage\">inner</persona-supervision>after"
        val event = supervision.copy(injected = supervision.injected!!.copy(line = line))
        val rows = projectTranscriptRows(listOf(event), emptyList())
        assertEquals("Before and after", searchableSlicesForRows(rows).single().searchableText)
    }

    @Test fun aScheduledFollowupKeepsItsOwnContent() {
        val followup = Injected("followup", "daily", line = "Morning check", detail = "Read the agenda")
        val item = Item("scheduled", 1, role = "user", kind = "text", text = followup.detail, injected = followup)
        val row = projectTranscriptRows(listOf(item), emptyList()).single() as TranscriptRow.MessageRow
        assertEquals(item.id, row.stableId)
        assertEquals(followup.detail, row.text)
        assertFalse(row.starEligible)
    }

    @Test fun aCorrectedEventCannotAbsorbAnOwnerPhotoOrReuseOldText() {
        val image = Item("photo", 10, role = "user", kind = "image", image = ImagePayload(mime = "image/png", lazy = true))
        val event = supervision.copy(text = "Private instructions\n<attached_images>\n/tmp/photo.png\n</attached_images>")
        val stabilizer = TranscriptRowTextStabilizer()
        stabilizer.stabilize(projectTranscriptRows(listOf(event.copy(injected = null)), emptyList()))
        val rows = stabilizer.stabilize(projectTranscriptRows(listOf(event, image), emptyList()))
        assertEquals(listOf(event.id, image.id), rows.map { it.stableId })
        assertEquals(listOf(image.id), (rows.last() as TranscriptRow.MessageRow).imageItemIds)
        assertEquals(event.injected!!.line, searchableSlicesForRows(rows).single().searchableText)
    }

    private val ownerPresentWakeBody =
        "📋 督办：用户已经在线或刚发来消息\n（这是 Persona 的督办消息，不是用户发的。）\n" + // i18n-ignore: canonical owner-present wake template
            "<persona-supervision level=\"triage\" />\n" +
            "你之前发起的「Approve signing」操作卡片在用户未查看时已过期，用户现在已出现，请立即当场重新发卡让用户处理。" // i18n-ignore: canonical owner-present wake template

    private fun testExportMeta() = SpatialTranscriptExportMeta(
        title = "Supervisor",
        agent = "Claude Code",
        computer = "Studio",
        folder = "~/work",
        exported = "2026-12-28 10:00",
    )

    private fun testExportWords() = SpatialTranscriptExportWords(
        you = "You",
        persona = "Persona",
        from = { "From $it" },
        computer = "Computer",
        folder = "Folder",
        agent = "Agent",
        exported = "Exported",
        thinking = "Thinking",
        input = "Input",
        result = "Result",
        error = "Error",
        image = "Image",
        visualization = "Visualization",
        cut = { "$it more characters" },
        cutUnknown = "Truncated",
        partial = { "Partial from $it" },
        partialUnknown = "Partial",
    )

    @Test fun ownerPresentSupervisionSourceRendersAsReadOnlyNoticeForOrdinaryAndLogicalRelays() {
        val beforeTool = Item("tool-before", 1, role = "assistant", kind = "tool_use", toolName = "Calendar")
        val ordinaryWake = Item(
            id = "wake-ordinary",
            seq = 2,
            ts = "2026-12-28T09:00:00Z",
            role = "user",
            kind = "text",
            text = ownerPresentWakeBody,
            source = MessageSource("supervision"),
        )
        val afterTool = Item("tool-after", 3, role = "assistant", kind = "tool_use", toolName = "Mail")
        val relayWake = Item(
            id = "wake-relay",
            seq = 4,
            ts = "2026-12-28T09:01:00Z",
            role = "user",
            kind = "text",
            text = "$ownerPresentWakeBody\n<attached_images>\n/tmp/photo.png\n</attached_images>",
            clientMsgId = "segment-once:relay-owner-1",
            source = MessageSource("supervision"),
        )
        val photo = Item("owner-photo", 5, role = "user", kind = "image", image = ImagePayload(mime = "image/png", lazy = true))
        val reply = Item("reply", 6, ts = "2026-12-28T09:02:00Z", role = "assistant", kind = "text", text = "Re-issuing card now.")

        val merged = SpatialParityCodecs.mergeSessionItems(
            emptyList(),
            listOf(beforeTool, ordinaryWake, afterTool, relayWake, photo, reply),
        )
        val rows = projectTranscriptRows(merged, emptyList())
        assertEquals(
            listOf("tools-tool-before", "wake-ordinary", "tools-tool-after", "wake-relay", "owner-photo", "reply"),
            rows.map { it.stableId },
        )
        val notices = rows.filterIsInstance<TranscriptRow.SupervisionRow>()
        assertEquals(listOf("wake-ordinary" to "", "wake-relay" to ""), notices.map { it.stableId to it.line })
        assertEquals(listOf(1, 1), rows.filterIsInstance<TranscriptRow.ToolGroupRow>().map { it.stepCount })
        val photoRow = rows[4] as TranscriptRow.MessageRow
        assertEquals(listOf("owner-photo"), photoRow.imageItemIds)
        val slices = searchableSlicesForRows(rows)
        assertTrue(slices.none { it.stableId == "wake-ordinary" || it.stableId == "wake-relay" })
        assertTrue(slices.none { "persona-supervision" in it.searchableText || "重新发卡" in it.searchableText }) // i18n-ignore: canonical template guard

        val md = SpatialTranscriptActionsModel.exportItemsMarkdown(
            items = merged,
            meta = testExportMeta(),
            words = testExportWords(),
            includeWork = false,
            partial = false,
        )
        assertTrue("_[Image]_" in md)
        assertFalse("persona-supervision" in md)
        assertFalse("重新发卡" in md) // i18n-ignore: canonical template guard
        assertFalse("用户已经在线" in md) // i18n-ignore: canonical template guard
        assertTrue("Re-issuing card now." in md)

        val wakeOnlyMd = SpatialTranscriptActionsModel.exportItemsMarkdown(
            items = listOf(ordinaryWake, relayWake, reply),
            meta = testExportMeta(),
            words = testExportWords(),
            includeWork = false,
            partial = false,
        )
        assertFalse("## You" in wakeOnlyMd)
        assertFalse("## Persona" in wakeOnlyMd)
        assertFalse("persona-supervision" in wakeOnlyMd)
        assertTrue("Re-issuing card now." in wakeOnlyMd)
    }

    @Test fun explicitSupervisionInjectedKindStripsTagsAndSurfacesDisplayLine() {
        val event = Item(
            id = "sup-kind",
            seq = 1,
            role = "user",
            kind = "text",
            text = ownerPresentWakeBody,
            injected = Injected(kind = "supervision", line = "Owner returned <persona-supervision level=\"triage\" />check"),
        )
        val row = projectTranscriptRows(listOf(event), emptyList()).single() as TranscriptRow.SupervisionRow
        assertEquals("Owner returned check", row.line)
        val md = SpatialTranscriptActionsModel.exportItemsMarkdown(
            items = listOf(event),
            meta = testExportMeta(),
            words = testExportWords(),
            includeWork = false,
            partial = false,
        )
        assertTrue("## Persona" in md)
        assertTrue("Owner returned check" in md)
        assertFalse("## You" in md)
        assertFalse("persona-supervision" in md)
    }

    @Test fun legacyHubSupervisionMessageSourceAndRelayBindingRespectOwnerFences() {
        val ordinaryEnvelope =
            "<persona-context kind=\"message-source\">{\"kind\":\"supervision\"}</persona-context>\n$ownerPresentWakeBody"
        val relayEnvelope =
            "<persona-context kind=\"message-source\">{\"kind\":\"supervision\",\"relay_id\":\"relay-42\"}</persona-context>\n$ownerPresentWakeBody"
        val ownerFencedPaste =
            "<persona-context kind=\"message-source\">{\"author\":\"user\"}</persona-context>\n$ordinaryEnvelope"
        val malformedFence =
            "<persona-context kind=\"message-source\">{not-json}</persona-context>\n📋 督办：你派出去的任务有 2 个要你处理\n（这是 Persona 的督办消息）" // i18n-ignore: legacy hub template
        val nonStringRelay =
            "<persona-context kind=\"message-source\">{\"kind\":\"supervision\",\"relay_id\":42}</persona-context>\n$ownerPresentWakeBody"
        val nonSupervisionSource =
            "<persona-context kind=\"message-source\">{\"kind\":\"conversation\",\"conversation_id\":\"c1\"}</persona-context>\nHello"

        val legacyOrdinary = Item("leg-ord", 1, role = "user", kind = "text", text = ordinaryEnvelope)
        val legacyRelayMatch = Item("leg-relay-ok", 2, role = "user", kind = "text", text = relayEnvelope, clientMsgId = "segment-once:relay-42")
        val legacyRelayNoId = Item("leg-relay-noid", 3, role = "user", kind = "text", text = ordinaryEnvelope, clientMsgId = "segment-once:relay-43")
        val legacyRelayMismatch = Item("leg-relay-bad", 4, role = "user", kind = "text", text = relayEnvelope, clientMsgId = "segment-once:relay-99")
        val legacyRelayBadType = Item("leg-relay-type", 5, role = "user", kind = "text", text = nonStringRelay, clientMsgId = "segment-once:relay-42")
        val ownerPastedRaw = Item("owner-raw", 6, role = "user", kind = "text", text = ownerPresentWakeBody, clientMsgId = "local-1")
        val ownerPastedRawUnmarked = Item("owner-raw-unmarked", 7, role = "user", kind = "text", text = ownerPresentWakeBody)
        val ownerPastedEnvelope = Item("owner-env", 8, role = "user", kind = "text", text = ordinaryEnvelope, clientMsgId = "local-2")
        val ownerProtected = Item("owner-fenced", 9, role = "user", kind = "text", text = ownerFencedPaste)
        val malformed = Item("malformed", 10, role = "user", kind = "text", text = malformedFence)
        val peerFrom = Item("peer-from", 11, role = "user", kind = "text", text = ordinaryEnvelope, from = "alice")
        val otherKind = Item("other-kind", 12, role = "user", kind = "text", text = nonSupervisionSource)
        val nonSupervisionWireSource = Item("wire-conv", 13, role = "user", kind = "text", text = ownerPresentWakeBody, source = MessageSource("conversation", conversationId = "c2"))

        val merged = SpatialParityCodecs.mergeSessionItems(
            emptyList(),
            listOf(
                legacyOrdinary,
                legacyRelayMatch,
                legacyRelayNoId,
                legacyRelayMismatch,
                legacyRelayBadType,
                ownerPastedRaw,
                ownerPastedRawUnmarked,
                ownerPastedEnvelope,
                ownerProtected,
                malformed,
                peerFrom,
                otherKind,
                nonSupervisionWireSource,
            ),
        )
        val rows = projectTranscriptRows(merged, emptyList())
        val supervisionIds = rows.filterIsInstance<TranscriptRow.SupervisionRow>().map { it.stableId }
        assertEquals(listOf("leg-ord", "leg-relay-ok", "leg-relay-noid"), supervisionIds)

        val messageIds = rows.filterIsInstance<TranscriptRow.MessageRow>().map { it.stableId }
        assertEquals(
            listOf(
                "leg-relay-bad",
                "leg-relay-type",
                "owner-raw",
                "owner-raw-unmarked",
                "owner-env",
                "owner-fenced",
                "malformed",
                "peer-from",
                "other-kind",
                "wire-conv",
            ),
            messageIds,
        )
        val ownerRawRow = rows.filterIsInstance<TranscriptRow.MessageRow>().single { it.stableId == "owner-raw" }
        assertTrue(ownerRawRow.isUser)
        assertEquals(ownerPresentWakeBody, ownerRawRow.text)

        // Direct raw export (without prior mergeSessionItems) also suppresses legacy supervision prompts.
        val rawExport = SpatialTranscriptActionsModel.exportItemsMarkdown(
            items = listOf(legacyOrdinary, legacyRelayMatch, ownerPastedRaw),
            meta = testExportMeta(),
            words = testExportWords(),
            includeWork = false,
            partial = false,
        )
        assertTrue("## You" in rawExport)
        assertEquals(1, Regex("## You").findAll(rawExport).count())
    }

    @Test fun mergeSessionItemsReconcilesExpandedSourceAndRevokesInferredSupervisionOnOwnerEcho() {
        val rawEnvelope =
            "<persona-context kind=\"message-source\">{\"kind\":\"supervision\",\"relay_id\":\"relay-7\"}</persona-context>\n$ownerPresentWakeBody"
        // 1) Expanded item without source gets server-attested supervision source on later truncated summary page.
        val expandedPlain = Item("exp-1", 1, role = "user", kind = "text", text = ownerPresentWakeBody)
        val summaryWithSource = expandedPlain.copy(
            text = ownerPresentWakeBody.take(16),
            fullSize = ownerPresentWakeBody.length,
            source = MessageSource("supervision"),
        )
        val promoted = SpatialParityCodecs.mergeSessionItems(listOf(expandedPlain), listOf(summaryWithSource))
        val promotedRow = projectTranscriptRows(promoted, emptyList()).single()
        assertTrue(promotedRow is TranscriptRow.SupervisionRow)
        assertEquals(ownerPresentWakeBody, promoted.single().text)

        // 2) Expanded legacy envelope inferred as supervision is revoked when a later echo proves owner authorship.
        val legacyExpanded = Item("exp-2", 2, role = "user", kind = "text", text = rawEnvelope)
        val history = SpatialParityCodecs.mergeSessionItems(emptyList(), listOf(legacyExpanded))
        assertTrue(projectTranscriptRows(history, emptyList()).single() is TranscriptRow.SupervisionRow)
        val ownerEcho = legacyExpanded.copy(text = rawEnvelope.take(20), fullSize = rawEnvelope.length, clientMsgId = "mine")
        val restored = SpatialParityCodecs.mergeSessionItems(history, listOf(ownerEcho))
        val restoredRow = projectTranscriptRows(restored, emptyList()).single() as TranscriptRow.MessageRow
        assertTrue(restoredRow.isUser)
        assertEquals(rawEnvelope, restoredRow.text)

        // 3) Expanded legacy envelope keeps supervision on matching logical relay echo, revokes on mismatched relay_id.
        val matchedRelayEcho = legacyExpanded.copy(
            text = rawEnvelope.take(20),
            fullSize = rawEnvelope.length,
            clientMsgId = "segment-once:relay-7",
        )
        val keptRelay = SpatialParityCodecs.mergeSessionItems(history, listOf(matchedRelayEcho))
        assertTrue(projectTranscriptRows(keptRelay, emptyList()).single() is TranscriptRow.SupervisionRow)

        val mismatchedRelayEcho = legacyExpanded.copy(
            text = rawEnvelope.take(20),
            fullSize = rawEnvelope.length,
            clientMsgId = "segment-once:relay-999",
        )
        val revokedRelay = SpatialParityCodecs.mergeSessionItems(history, listOf(mismatchedRelayEcho))
        assertTrue(projectTranscriptRows(revokedRelay, emptyList()).single() is TranscriptRow.MessageRow)

        // All 6 arrival orders of (S=truncated supervision summary, R=mismatched relay summary, F=expanded envelope)
        // revalidate the revealed relay_id on expansion and converge to the same MessageRow; matching relay-7 stays SupervisionRow.
        val truncSupSummary = mismatchedRelayEcho.copy(clientMsgId = null, source = MessageSource("supervision"))
        val mismatchOrders = listOf(
            listOf(truncSupSummary, mismatchedRelayEcho, legacyExpanded),
            listOf(truncSupSummary, legacyExpanded, mismatchedRelayEcho),
            listOf(mismatchedRelayEcho, truncSupSummary, legacyExpanded),
            listOf(mismatchedRelayEcho, legacyExpanded, truncSupSummary),
            listOf(legacyExpanded, truncSupSummary, mismatchedRelayEcho),
            listOf(legacyExpanded, mismatchedRelayEcho, truncSupSummary),
        )
        for (order in mismatchOrders) {
            val folded = order.fold(emptyList<Item>()) { acc, next -> SpatialParityCodecs.mergeSessionItems(acc, listOf(next)) }
            assertEquals(revokedRelay, folded)
            assertTrue(projectTranscriptRows(folded, emptyList()).single() is TranscriptRow.MessageRow)
        }
        // Associative replay: pre-merged truncated summary P = merge(R, S) never resurrects supervision in any grouping.
        val preMergedTrunc = SpatialParityCodecs.mergeSessionItems(listOf(mismatchedRelayEcho), listOf(truncSupSummary))
        val pThenF = SpatialParityCodecs.mergeSessionItems(preMergedTrunc, listOf(legacyExpanded))
        val fThenP = SpatialParityCodecs.mergeSessionItems(listOf(legacyExpanded), preMergedTrunc)
        val revokedThenP = SpatialParityCodecs.mergeSessionItems(revokedRelay, preMergedTrunc)
        assertEquals(revokedRelay, pThenF)
        assertEquals(revokedRelay, fThenP)
        assertEquals(revokedRelay, revokedThenP)
        assertTrue(projectTranscriptRows(fThenP, emptyList()).single() is TranscriptRow.MessageRow)
        val matchingRelayOrders = listOf(
            listOf(truncSupSummary, matchedRelayEcho, legacyExpanded),
            listOf(truncSupSummary, legacyExpanded, matchedRelayEcho),
            listOf(matchedRelayEcho, truncSupSummary, legacyExpanded),
        )
        for (order in matchingRelayOrders) {
            val folded = order.fold(emptyList<Item>()) { acc, next -> SpatialParityCodecs.mergeSessionItems(acc, listOf(next)) }
            assertTrue(projectTranscriptRows(folded, emptyList()).single() is TranscriptRow.SupervisionRow)
        }

        // 4) Expanded legacy envelope revoked when summary arrives with server-attested non-supervision source.
        val convSourceSummary = legacyExpanded.copy(
            text = rawEnvelope.take(20),
            fullSize = rawEnvelope.length,
            source = MessageSource("conversation", conversationId = "other"),
        )
        val revokedBySource = SpatialParityCodecs.mergeSessionItems(history, listOf(convSourceSummary))
        assertTrue(projectTranscriptRows(revokedBySource, emptyList()).single() is TranscriptRow.MessageRow)
        // Late relay-only update after an explicit non-supervision source or injected preserves it in both orders.
        val convThenRelay = SpatialParityCodecs.mergeSessionItems(revokedBySource, listOf(matchedRelayEcho))
        val relayThenConv = SpatialParityCodecs.mergeSessionItems(keptRelay, listOf(convSourceSummary))
        assertEquals(convThenRelay, relayThenConv)
        assertTrue(projectTranscriptRows(convThenRelay, emptyList()).single() is TranscriptRow.MessageRow)

        val nonSupInjected = legacyExpanded.copy(injected = Injected(kind = "task_notice", state = "done", line = "Done"))
        val injectedThenRelay = SpatialParityCodecs.mergeSessionItems(listOf(nonSupInjected), listOf(matchedRelayEcho))
        val relayThenInjected = SpatialParityCodecs.mergeSessionItems(listOf(matchedRelayEcho), listOf(nonSupInjected))
        assertEquals(injectedThenRelay, relayThenInjected)
        assertTrue(projectTranscriptRows(injectedThenRelay, emptyList()).single() is TranscriptRow.MessageRow)

        // 5) Reverse order: truncated summary with server-attested supervision source -> full expansion without source
        // preserves supervision AND stays idempotent on replay.
        val expandedFromSummary = SpatialParityCodecs.mergeSessionItems(listOf(summaryWithSource), listOf(expandedPlain))
        assertTrue(projectTranscriptRows(expandedFromSummary, emptyList()).single() is TranscriptRow.SupervisionRow)
        assertEquals(ownerPresentWakeBody, expandedFromSummary.single().text)
        assertEquals(
            expandedFromSummary,
            SpatialParityCodecs.mergeSessionItems(expandedFromSummary, listOf(expandedPlain)),
        )

        // 6) Subsequent corrections on keptRelay revoke supervision (owner echo, mismatched relay echo, peer from).
        val revokedAfterRelayByOwner = SpatialParityCodecs.mergeSessionItems(keptRelay, listOf(ownerEcho))
        assertTrue(projectTranscriptRows(revokedAfterRelayByOwner, emptyList()).single() is TranscriptRow.MessageRow)
        assertEquals("mine", revokedAfterRelayByOwner.single().clientMsgId)

        val revokedAfterRelayByMismatch = SpatialParityCodecs.mergeSessionItems(keptRelay, listOf(mismatchedRelayEcho))
        assertTrue(projectTranscriptRows(revokedAfterRelayByMismatch, emptyList()).single() is TranscriptRow.MessageRow)
        assertEquals("segment-once:relay-999", revokedAfterRelayByMismatch.single().clientMsgId)

        val peerSummary = legacyExpanded.copy(text = rawEnvelope.take(20), fullSize = rawEnvelope.length, from = "alice")
        val revokedByPeer = SpatialParityCodecs.mergeSessionItems(history, listOf(peerSummary))
        assertTrue(projectTranscriptRows(revokedByPeer, emptyList()).single() is TranscriptRow.MessageRow)
        assertEquals("alice", revokedByPeer.single().from)

        // 7) Replaying a previously normalized legacy page over an owner-corrected or peer-corrected item never resurrects supervision.
        val replayedLegacyOverOwner = SpatialParityCodecs.mergeSessionItems(restored, history)
        assertTrue(projectTranscriptRows(replayedLegacyOverOwner, emptyList()).single() is TranscriptRow.MessageRow)
        assertEquals("mine", replayedLegacyOverOwner.single().clientMsgId)

        val truncLegacySummary = legacyExpanded.copy(text = rawEnvelope.take(100), fullSize = rawEnvelope.length)
        val normalizedTruncSummary = SpatialParityCodecs.mergeSessionItems(emptyList(), listOf(truncLegacySummary))
        val replayedTruncOverOwner = SpatialParityCodecs.mergeSessionItems(restored, normalizedTruncSummary)
        assertTrue(projectTranscriptRows(replayedTruncOverOwner, emptyList()).single() is TranscriptRow.MessageRow)

        val replayedLegacyOverPeer = SpatialParityCodecs.mergeSessionItems(revokedByPeer, listOf(legacyExpanded))
        assertTrue(projectTranscriptRows(replayedLegacyOverPeer, emptyList()).single() is TranscriptRow.MessageRow)
        assertEquals("alice", replayedLegacyOverPeer.single().from)

        // 8) Expansion preserves authoritative Injected("supervision", line = "") even when summary carries segment-once:relay ID.
        val injectedSummary = Item(
            id = "inj-exp",
            seq = 10,
            role = "user",
            kind = "text",
            text = ownerPresentWakeBody.take(20),
            fullSize = ownerPresentWakeBody.length,
            clientMsgId = "segment-once:relay-7",
            injected = Injected(kind = "supervision", line = ""),
        )
        val injectedExpanded = Item(
            id = "inj-exp",
            seq = 10,
            role = "user",
            kind = "text",
            text = ownerPresentWakeBody,
            injected = Injected(kind = "supervision", line = ""),
        )
        val mergedInjectedExpansion = SpatialParityCodecs.mergeSessionItems(listOf(injectedSummary), listOf(injectedExpanded))
        assertTrue(projectTranscriptRows(mergedInjectedExpansion, emptyList()).single() is TranscriptRow.SupervisionRow)

        // 9) Truncation suffix making summary longer than full text still preserves server-attested supervision source on expansion,
        // and two differently sized truncated summaries also keep source.
        val shortBody = "Owner-present wake"
        val suffixedSummary = Item(
            id = "suf-exp",
            seq = 11,
            role = "user",
            kind = "text",
            text = "Owner-present wak\n…（已截断）", // i18n-ignore: synthetic hub cut suffix
            fullSize = shortBody.length,
            source = MessageSource("supervision"),
        )
        val shortExpanded = Item("suf-exp", 11, role = "user", kind = "text", text = shortBody)
        val mergedSuffixed = SpatialParityCodecs.mergeSessionItems(listOf(suffixedSummary), listOf(shortExpanded))
        assertTrue(projectTranscriptRows(mergedSuffixed, emptyList()).single() is TranscriptRow.SupervisionRow)
        val secondTruncSummary = suffixedSummary.copy(text = "Owner-pre", fullSize = shortBody.length + 5, source = null)
        val mergedTwoTrunc = SpatialParityCodecs.mergeSessionItems(listOf(suffixedSummary), listOf(secondTruncSummary))
        assertTrue(projectTranscriptRows(mergedTwoTrunc, emptyList()).single() is TranscriptRow.SupervisionRow)

        // 10) Canonical counted supervision envelope with relay_id: mismatched relay stays revoked on replay,
        // and truncated -> full expansion recovers the canonical display line.
        val countedEnvelope =
            "<persona-context kind=\"message-source\">{\"kind\":\"supervision\",\"relay_id\":\"relay-7\"}</persona-context>\n" +
                "📋 督办：你派出去的任务有 2 个要你处理\n（这是 Persona 的督办消息）\n<persona-supervision level=\"triage\" />" // i18n-ignore: legacy hub template
        val countedFull = Item("cnt-1", 12, role = "user", kind = "text", text = countedEnvelope)
        val countedNorm = SpatialParityCodecs.mergeSessionItems(emptyList(), listOf(countedFull))
        val countedMismatched = SpatialParityCodecs.mergeSessionItems(
            countedNorm,
            listOf(countedFull.copy(text = countedEnvelope.take(30), fullSize = countedEnvelope.length, clientMsgId = "segment-once:relay-999")),
        )
        val countedReplayed = SpatialParityCodecs.mergeSessionItems(countedMismatched, countedNorm)
        assertTrue(projectTranscriptRows(countedReplayed, emptyList()).single() is TranscriptRow.MessageRow)

        val countedTrunc = Item(
            id = "cnt-2",
            seq = 13,
            role = "user",
            kind = "text",
            text = countedEnvelope.substringBefore("（这是"), // i18n-ignore: legacy hub template cut mid-body
            fullSize = countedEnvelope.length,
        )
        val truncNorm = SpatialParityCodecs.mergeSessionItems(emptyList(), listOf(countedTrunc))
        assertEquals("", (projectTranscriptRows(truncNorm, emptyList()).single() as TranscriptRow.SupervisionRow).line)
        val expandedCounted = SpatialParityCodecs.mergeSessionItems(truncNorm, listOf(countedFull.copy(id = "cnt-2", seq = 13)))
        assertEquals(
            "督办：2 个派出去的任务要处理", // i18n-ignore: legacy hub line
            (projectTranscriptRows(expandedCounted, emptyList()).single() as TranscriptRow.SupervisionRow).line,
        )

        // 11) Late logical-relay ID arriving after supervision source preserves supervision in both arrival orders.
        val wakeWithSourceOnly = Item(
            id = "late-relay",
            seq = 14,
            role = "user",
            kind = "text",
            text = ownerPresentWakeBody,
            source = MessageSource("supervision"),
        )
        val wakeWithRelayIdOnly = wakeWithSourceOnly.copy(
            source = null,
            clientMsgId = "segment-once:relay-owner-1",
        )
        val sourceThenRelay = SpatialParityCodecs.mergeSessionItems(listOf(wakeWithSourceOnly), listOf(wakeWithRelayIdOnly))
        val relayThenSource = SpatialParityCodecs.mergeSessionItems(listOf(wakeWithRelayIdOnly), listOf(wakeWithSourceOnly))
        assertTrue(projectTranscriptRows(sourceThenRelay, emptyList()).single() is TranscriptRow.SupervisionRow)
        assertTrue(projectTranscriptRows(relayThenSource, emptyList()).single() is TranscriptRow.SupervisionRow)

        // 12) Rewritten record with a different sourceFingerprint never inherits previous supervision provenance.
        val fpSupervision = Item(
            id = "fp-item",
            seq = 15,
            role = "user",
            kind = "text",
            text = ownerPresentWakeBody.take(20),
            fullSize = ownerPresentWakeBody.length,
            source = MessageSource("supervision"),
            sourceFingerprint = "fp-supervision-A",
        )
        val fpOwnerRewrite = Item(
            id = "fp-item",
            seq = 15,
            role = "user",
            kind = "text",
            text = "Actual owner message after rewrite",
            sourceFingerprint = "fp-owner-B",
        )
        val rewritten = SpatialParityCodecs.mergeSessionItems(listOf(fpSupervision), listOf(fpOwnerRewrite))
        val rewrittenRow = projectTranscriptRows(rewritten, emptyList()).single() as TranscriptRow.MessageRow
        assertTrue(rewrittenRow.isUser)
        assertEquals("Actual owner message after rewrite", rewrittenRow.text)

        // 13) Withdrawn stays monotonic in both directions (expanded -> withdrawn summary AND withdrawn summary -> expanded replay).
        val expandedOwner = Item("wd-1", 16, role = "user", kind = "text", text = "Long expanded owner text to withdraw")
        val withdrawnSummary = expandedOwner.copy(text = "Long...", fullSize = expandedOwner.text!!.length, withdrawn = true)
        val mergedWithdrawn = SpatialParityCodecs.mergeSessionItems(listOf(expandedOwner), listOf(withdrawnSummary))
        assertTrue(mergedWithdrawn.single().withdrawn)
        assertTrue(projectTranscriptRows(mergedWithdrawn, emptyList()).isEmpty())
        val replayedExpandedAfterWithdrawn = SpatialParityCodecs.mergeSessionItems(listOf(withdrawnSummary), listOf(expandedOwner))
        assertTrue(replayedExpandedAfterWithdrawn.single().withdrawn)
        assertTrue(projectTranscriptRows(replayedExpandedAfterWithdrawn, emptyList()).isEmpty())
        val withdrawnMd = SpatialTranscriptActionsModel.exportItemsMarkdown(
            items = replayedExpandedAfterWithdrawn,
            meta = testExportMeta(),
            words = testExportWords(),
            includeWork = false,
            partial = false,
        )
        assertFalse("Long expanded owner text" in withdrawnMd)

        // 13b) One-sided sourceFingerprint isolates rewritten records even when the prior item had no fingerprint.
        val noFpExpandedSup = Item(
            id = "fp-one-sided",
            seq = 16,
            role = "user",
            kind = "text",
            text = ownerPresentWakeBody,
            source = MessageSource("supervision"),
        )
        val fpOwnerSummaryRewrite = Item(
            id = "fp-one-sided",
            seq = 16,
            role = "user",
            kind = "text",
            text = "Owner rewrite...",
            fullSize = 40,
            sourceFingerprint = "fp-B",
        )
        val isolatedOneSided = SpatialParityCodecs.mergeSessionItems(listOf(noFpExpandedSup), listOf(fpOwnerSummaryRewrite))
        val isolatedRow = projectTranscriptRows(isolatedOneSided, emptyList()).single() as TranscriptRow.MessageRow
        assertTrue(isolatedRow.isUser)
        assertEquals("Owner rewrite...", isolatedRow.text)

        // 14) Longer cut-suffixed summary replayed over expanded legacy counted notice keeps the expanded body and display line.
        val canonicalCounted =
            "📋 督办：你派出去的任务有 2 个要你处理\n（这是 Persona 的督办消息）\n<persona-supervision level=\"triage\" />" // i18n-ignore: legacy hub template
        val expandedCountedLegacy = Item("cnt-replay", 17, role = "user", kind = "text", text = canonicalCounted)
        val longerCutSummary = expandedCountedLegacy.copy(
            text = canonicalCounted.dropLast(2) + "\n…（已截断，完整内容请展开查看）", // i18n-ignore: synthetic hub cut suffix
            fullSize = canonicalCounted.toByteArray(Charsets.UTF_8).size,
        )
        assertTrue(longerCutSummary.text!!.length > expandedCountedLegacy.text!!.length)
        val keptOverLongerSummary = SpatialParityCodecs.mergeSessionItems(listOf(expandedCountedLegacy), listOf(longerCutSummary))
        assertEquals(canonicalCounted, keptOverLongerSummary.single().text)
        assertEquals(
            "督办：2 个派出去的任务要处理", // i18n-ignore: legacy hub line
            (projectTranscriptRows(keptOverLongerSummary, emptyList()).single() as TranscriptRow.SupervisionRow).line,
        )

        // 15) Correcting any injected item (supervision or task_notice) to an incompatible source drops stale injected
        // so both starEligible and Markdown export match a fresh load.
        val injectedOnly = Item(
            id = "star-fix",
            seq = 18,
            role = "user",
            kind = "text",
            text = "Normal message",
            injected = Injected(kind = "system", state = "supervise", line = "Supervision"),
        )
        val correctedToConv = injectedOnly.copy(
            source = MessageSource("conversation", conversationId = "c-1"),
            injected = null,
        )
        val mergedCorrected = SpatialParityCodecs.mergeSessionItems(listOf(injectedOnly), listOf(correctedToConv))
        val freshRow = projectTranscriptRows(listOf(correctedToConv), emptyList()).single() as TranscriptRow.MessageRow
        val mergedRow = projectTranscriptRows(mergedCorrected, emptyList()).single() as TranscriptRow.MessageRow
        assertEquals(freshRow.starEligible, mergedRow.starEligible)
        assertTrue(mergedRow.starEligible)

        val taskNoticeItem = Item(
            id = "star-fix-task",
            seq = 19,
            role = "user",
            kind = "text",
            text = "Corrected conversation text",
            injected = Injected(kind = "task_notice", state = "done", line = "Stale task done"),
        )
        val taskCorrectedToConv = taskNoticeItem.copy(
            source = MessageSource("conversation", conversationId = "c-2"),
            injected = null,
        )
        val mergedTaskCorrected = SpatialParityCodecs.mergeSessionItems(listOf(taskNoticeItem), listOf(taskCorrectedToConv))
        val freshTaskRow = projectTranscriptRows(listOf(taskCorrectedToConv), emptyList()).single() as TranscriptRow.MessageRow
        val mergedTaskRow = projectTranscriptRows(mergedTaskCorrected, emptyList()).single() as TranscriptRow.MessageRow
        assertEquals(freshTaskRow.starEligible, mergedTaskRow.starEligible)
        assertTrue(mergedTaskRow.starEligible)
        val correctedTaskMd = SpatialTranscriptActionsModel.exportItemsMarkdown(
            items = mergedTaskCorrected,
            meta = testExportMeta(),
            words = testExportWords(),
            includeWork = false,
            partial = false,
        )
        assertTrue("Corrected conversation text" in correctedTaskMd)
        assertFalse("Stale task done" in correctedTaskMd)

        // 16) Reverse replay cycle taskNotice -> conv -> taskNotice -> conv keeps authoritative conversation source
        // dominant over stale task_notice without resurrecting stale injected.
        val replayedStaleTask = SpatialParityCodecs.mergeSessionItems(mergedTaskCorrected, listOf(taskNoticeItem))
        assertEquals(taskCorrectedToConv.source, replayedStaleTask.single().source)
        assertEquals(null, replayedStaleTask.single().injected)
        val reCorrectedToConv = SpatialParityCodecs.mergeSessionItems(replayedStaleTask, listOf(taskCorrectedToConv))
        assertEquals(null, reCorrectedToConv.single().injected)
        val reCorrectedRow = projectTranscriptRows(reCorrectedToConv, emptyList()).single() as TranscriptRow.MessageRow
        assertTrue(reCorrectedRow.starEligible)

        // 17) Sender metadata (from / clientMsgId) never crosses record boundaries when seq changes.
        val seq1Peer = Item("seq-cross", 1, role = "user", kind = "text", text = "Hi", from = "alice", clientMsgId = "old-cid")
        val seq2LegacySup = Item(
            id = "seq-cross",
            seq = 2,
            role = "user",
            kind = "text",
            text = "<persona-context kind=\"message-source\">{\"kind\":\"supervision\"}</persona-context>\n$ownerPresentWakeBody",
        )
        val crossed = SpatialParityCodecs.mergeSessionItems(listOf(seq1Peer), listOf(seq2LegacySup))
        assertEquals(null, crossed.single().from)
        assertEquals(null, crossed.single().clientMsgId)
        assertTrue(projectTranscriptRows(crossed, emptyList()).single() is TranscriptRow.SupervisionRow)
    }

    @Test fun explicitNonSupervisionSourceOverridesStaleInjectedAndRawProjectionMatchesMergeAndGoCaseInsensitiveJson() {
        // Explicit non-supervision source wins over stale supervision injected in both projection and export,
        // and fast path / slow path / replay agree on starEligible.
        val overridden = Item(
            id = "override-1",
            seq = 1,
            role = "user",
            kind = "text",
            text = "Message from another conversation",
            source = MessageSource("conversation", conversationId = "c-9"),
            injected = Injected(kind = "supervision", line = ""),
        )
        val overriddenRow = projectTranscriptRows(listOf(overridden), emptyList()).single() as TranscriptRow.MessageRow
        assertEquals("Message from another conversation", overriddenRow.text)
        val fastPathRow = projectTranscriptRows(
            SpatialParityCodecs.mergeSessionItems(emptyList(), listOf(overridden)),
            emptyList(),
        ).single() as TranscriptRow.MessageRow
        val slowPathRow = projectTranscriptRows(
            SpatialParityCodecs.mergeSessionItems(listOf(overridden), listOf(overridden)),
            emptyList(),
        ).single() as TranscriptRow.MessageRow
        assertEquals(overriddenRow.starEligible, fastPathRow.starEligible)
        assertEquals(fastPathRow.starEligible, slowPathRow.starEligible)
        val overriddenSummary = overridden.copy(
            source = null,
            text = "Message",
            fullSize = overridden.text!!.length,
        )
        val overriddenThenSummary = SpatialParityCodecs.mergeSessionItems(listOf(overridden), listOf(overriddenSummary))
        val summaryThenOverridden = SpatialParityCodecs.mergeSessionItems(listOf(overriddenSummary), listOf(overridden))
        assertEquals(overriddenThenSummary, summaryThenOverridden)
        assertTrue(projectTranscriptRows(overriddenThenSummary, emptyList()).single() is TranscriptRow.MessageRow)
        val overriddenWithFrom = overridden.copy(from = "alice")
        val summaryWithSameFromAndRelay = overriddenSummary.copy(from = "alice", clientMsgId = "segment-once:relay-7")
        val fromFullThenSummary = SpatialParityCodecs.mergeSessionItems(listOf(overriddenWithFrom), listOf(summaryWithSameFromAndRelay))
        val fromSummaryThenFull = SpatialParityCodecs.mergeSessionItems(listOf(summaryWithSameFromAndRelay), listOf(overriddenWithFrom))
        assertEquals(fromFullThenSummary, fromSummaryThenFull)
        assertTrue(projectTranscriptRows(fromFullThenSummary, emptyList()).single() is TranscriptRow.MessageRow)
        // Late `from` arriving on a summary over an authoritative non-supervision source preserves that source in both orders.
        val lateFromFullThenSummary = SpatialParityCodecs.mergeSessionItems(listOf(overridden), listOf(summaryWithSameFromAndRelay))
        val lateFromSummaryThenFull = SpatialParityCodecs.mergeSessionItems(listOf(summaryWithSameFromAndRelay), listOf(overridden))
        assertEquals(lateFromFullThenSummary, lateFromSummaryThenFull)
        assertTrue(projectTranscriptRows(lateFromFullThenSummary, emptyList()).single() is TranscriptRow.MessageRow)
        val lateFromMd = SpatialTranscriptActionsModel.exportItemsMarkdown(
            items = lateFromFullThenSummary,
            meta = testExportMeta(),
            words = testExportWords(),
            includeWork = false,
            partial = false,
        )
        assertTrue("Message from another conversation" in lateFromMd)

        // Three-way replay across all 6 permutations of (F=overriddenWithFrom, S=summaryWithSameFromAndRelay, C=cleanConvSummary)
        // converges to the exact same MessageRow with authoritative conversation source intact.
        val cleanConvSummary = summaryWithSameFromAndRelay.copy(source = overriddenWithFrom.source, injected = null)
        val trios = listOf(
            listOf(overriddenWithFrom, cleanConvSummary, summaryWithSameFromAndRelay),
            listOf(cleanConvSummary, overriddenWithFrom, summaryWithSameFromAndRelay),
            listOf(overriddenWithFrom, summaryWithSameFromAndRelay, cleanConvSummary),
            listOf(summaryWithSameFromAndRelay, overriddenWithFrom, cleanConvSummary),
            listOf(cleanConvSummary, summaryWithSameFromAndRelay, overriddenWithFrom),
            listOf(summaryWithSameFromAndRelay, cleanConvSummary, overriddenWithFrom),
        )
        val expectedTrio = SpatialParityCodecs.mergeSessionItems(
            SpatialParityCodecs.mergeSessionItems(listOf(overriddenWithFrom), listOf(cleanConvSummary)),
            listOf(summaryWithSameFromAndRelay),
        )
        for (order in trios) {
            val folded = order.fold(emptyList<Item>()) { acc, next -> SpatialParityCodecs.mergeSessionItems(acc, listOf(next)) }
            assertEquals(expectedTrio, folded)
            val row = projectTranscriptRows(folded, emptyList()).single() as TranscriptRow.MessageRow
            assertTrue(row.starEligible)
            assertEquals(overridden.text, row.text)
        }

        // Incompatible incoming injected never erases a compatible previous injected (patrol + daily followup) in either order.
        val patrolFollowup = Injected("followup", "daily", line = "Morning check", detail = "Read the agenda")
        val patrolFull = Item(
            id = "patrol-1",
            seq = 20,
            role = "user",
            kind = "text",
            text = patrolFollowup.detail,
            source = MessageSource("patrol"),
            injected = patrolFollowup,
        )
        val patrolBadSummary = patrolFull.copy(
            text = "Read",
            fullSize = patrolFollowup.detail!!.length,
            injected = Injected(kind = "supervision", line = ""),
        )
        val patrolFullThenBad = SpatialParityCodecs.mergeSessionItems(listOf(patrolFull), listOf(patrolBadSummary))
        val patrolBadThenFull = SpatialParityCodecs.mergeSessionItems(listOf(patrolBadSummary), listOf(patrolFull))
        assertEquals(patrolFullThenBad, patrolBadThenFull)
        assertEquals(patrolFollowup, patrolFullThenBad.single().injected)
        val patrolRow = projectTranscriptRows(patrolFullThenBad, emptyList()).single() as TranscriptRow.MessageRow
        assertFalse(patrolRow.starEligible)
        val patrolMd = SpatialTranscriptActionsModel.exportItemsMarkdown(
            items = patrolFullThenBad,
            meta = testExportMeta(),
            words = testExportWords(),
            includeWork = false,
            partial = false,
        )
        assertTrue("## Persona" in patrolMd)
        assertFalse("## You" in patrolMd)

        // All 6 permutations of late-arriving patrol source when summary omits fields
        // (A=full+followup/no source, B=trunc/no source/no injected, C=trunc+patrol/no injected)
        // converge identically to patrolFullThenBad with followup/daily preserved and Persona attribution.
        val patrolA = patrolFull.copy(source = null)
        val patrolB = patrolBadSummary.copy(source = null, injected = null)
        val patrolC = patrolBadSummary.copy(injected = null)
        val patrolPerms = listOf(
            listOf(patrolA, patrolB, patrolC),
            listOf(patrolA, patrolC, patrolB),
            listOf(patrolB, patrolA, patrolC),
            listOf(patrolB, patrolC, patrolA),
            listOf(patrolC, patrolA, patrolB),
            listOf(patrolC, patrolB, patrolA),
        )
        for (order in patrolPerms) {
            val folded = order.fold(emptyList<Item>()) { acc, next -> SpatialParityCodecs.mergeSessionItems(acc, listOf(next)) }
            assertEquals(patrolFullThenBad, folded)
            val row = projectTranscriptRows(folded, emptyList()).single() as TranscriptRow.MessageRow
            assertFalse(row.starEligible)
            val md = SpatialTranscriptActionsModel.exportItemsMarkdown(
                items = folded,
                meta = testExportMeta(),
                words = testExportWords(),
                includeWork = false,
                partial = false,
            )
            assertTrue("## Persona" in md)
            assertFalse("## You" in md)
        }
        val overriddenMd = SpatialTranscriptActionsModel.exportItemsMarkdown(
            items = listOf(overridden),
            meta = testExportMeta(),
            words = testExportWords(),
            includeWork = false,
            partial = false,
        )
        assertTrue("Message from another conversation" in overriddenMd)

        // Raw projectTranscriptRows (without prior mergeSessionItems) still recognizes legacy envelopes and skips photo absorption.
        val rawLegacy = Item(
            id = "raw-leg",
            seq = 2,
            role = "user",
            kind = "text",
            text = "<persona-context kind=\"message-source\">{\"kind\":\"supervision\"}</persona-context>\n$ownerPresentWakeBody\n<attached_images>\n/tmp/a.png\n</attached_images>",
        )
        val photo = Item("raw-photo", 3, role = "user", kind = "image", image = ImagePayload(mime = "image/png", lazy = true))
        val rawRows = projectTranscriptRows(listOf(rawLegacy, photo), emptyList())
        assertEquals(listOf("raw-leg", "raw-photo"), rawRows.map { it.stableId })
        assertTrue(rawRows[0] is TranscriptRow.SupervisionRow)
        assertEquals(listOf("raw-photo"), (rawRows[1] as TranscriptRow.MessageRow).imageItemIds)

        // Go encoding/json strict RFC 8259, strings.TrimSpace, duplicate-key, and case-insensitive key parity.
        val upperAuthorFence = Item(
            id = "upper-author",
            seq = 4,
            role = "user",
            kind = "text",
            text = "<persona-context kind=\"message-source\">{\"kind\":\"supervision\",\"Author\":\"user\"}</persona-context>\n$ownerPresentWakeBody",
        )
        val upperRelayMismatch = Item(
            id = "upper-relay-bad",
            seq = 5,
            role = "user",
            kind = "text",
            text = "<persona-context kind=\"message-source\">{\"kind\":\"supervision\",\"RELAY_ID\":\"relay-other\"}</persona-context>\n$ownerPresentWakeBody",
            clientMsgId = "segment-once:relay-1",
        )
        val dupAuthorNullPreservesFence = Item(
            id = "dup-author-null",
            seq = 6,
            role = "user",
            kind = "text",
            text = "<persona-context kind=\"message-source\">{\"kind\":\"supervision\",\"author\":\"user\",\"author\":null}</persona-context>\n$ownerPresentWakeBody",
        )
        val dupKindNullPreservesSupervision = Item(
            id = "dup-kind-null",
            seq = 7,
            role = "user",
            kind = "text",
            text = "<persona-context kind=\"message-source\">{\"kind\":\"supervision\",\"kind\":null}</persona-context>\n$ownerPresentWakeBody",
        )
        val dupBadTypeFailsFirst = Item(
            id = "dup-bad-type",
            seq = 8,
            role = "user",
            kind = "text",
            text = "<persona-context kind=\"message-source\">{\"kind\":\"supervision\",\"author\":123,\"author\":\"bot\"}</persona-context>\n$ownerPresentWakeBody",
        )
        val leadingZeroNumberRejected = Item(
            id = "bad-num-01",
            seq = 9,
            role = "user",
            kind = "text",
            text = "<persona-context kind=\"message-source\">{\"kind\":\"supervision\",\"extra\":01}</persona-context>\n$ownerPresentWakeBody",
        )
        val controlCharNotTrimmed = Item(
            id = "bad-ctrl-1c",
            seq = 10,
            role = "user",
            kind = "text",
            text = "<persona-context kind=\"message-source\">\u001C{\"kind\":\"supervision\"}\u001C</persona-context>\n$ownerPresentWakeBody",
        )
        val upperKindValid = Item(
            id = "upper-kind-ok",
            seq = 11,
            role = "user",
            kind = "text",
            text = "<persona-context kind=\"message-source\">{\"KIND\":\"supervision\",\"RELAY_ID\":\"relay-7\"}</persona-context>\n$ownerPresentWakeBody",
            clientMsgId = "segment-once:relay-7",
        )
        val caseRows = projectTranscriptRows(
            listOf(
                upperAuthorFence,
                upperRelayMismatch,
                dupAuthorNullPreservesFence,
                dupKindNullPreservesSupervision,
                dupBadTypeFailsFirst,
                leadingZeroNumberRejected,
                controlCharNotTrimmed,
                upperKindValid,
            ),
            emptyList(),
        )
        assertEquals(
            listOf("dup-kind-null", "upper-kind-ok"),
            caseRows.filterIsInstance<TranscriptRow.SupervisionRow>().map { it.stableId },
        )
        assertEquals(
            listOf(
                "upper-author",
                "upper-relay-bad",
                "dup-author-null",
                "dup-bad-type",
                "bad-num-01",
                "bad-ctrl-1c",
            ),
            caseRows.filterIsInstance<TranscriptRow.MessageRow>().map { it.stableId },
        )
    }
}
