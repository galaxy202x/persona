package persona.core.data

import kotlinx.coroutines.ExperimentalCoroutinesApi
import kotlinx.coroutines.flow.MutableSharedFlow
import kotlinx.coroutines.flow.MutableStateFlow
import kotlinx.coroutines.test.runCurrent
import kotlinx.coroutines.test.runTest
import kotlinx.serialization.json.Json
import kotlinx.serialization.json.JsonObject
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertNotNull
import org.junit.Assert.assertTrue
import org.junit.Test
import persona.core.contracts.*
import persona.core.contracts.api.*
import persona.core.domain.answer.AnswerAction
import persona.core.domain.answer.AnswerBuilder
import persona.core.domain.answer.AnswerContext
import persona.core.domain.answer.AnswerDraft
import persona.core.domain.answer.AnswerEntry
import persona.core.domain.answer.hasReviewableGatedCommandBody

/**
 * Regression tests ensuring live [InteractionEvent] updates and [HubInteractionCenter.refresh] snapshots
 * preserve outbound preview degradation when the server drops `message_preview` on the same occurrence.
 */
@OptIn(ExperimentalCoroutinesApi::class)
class HubInteractionCenterOutboundDegradationTest {
    private fun gatedCardWithPreview(id: String, channel: String?): Interaction = Interaction(
        id = id,
        machineId = "mac",
        sessionId = "s1",
        kind = "permission",
        toolName = "Bash",
        createdAt = "2026-12-30T04:00:00Z",
        outwardWrite = true,
        decisionClass = "outward",
        gatedCommand = GatedCommandSummary(risk = "outward"),
        summary = "lark-cli im messages create",
        toolInput = Json.parseToJsonElement("""{"command":"lark-cli im messages create"}"""),
        messagePreview = MessagePreview(body = "Original outbound body", channel = channel),
    )

    @Test fun liveEventDroppingPreviewPreservesDegradationAndBlocksConversationAllow() = runTest {
        val withChannel = gatedCardWithPreview("ix-live-ch", channel = "lark")
        val withoutChannel = gatedCardWithPreview("ix-live-noch", channel = null)
        val connection = Connection()
        val center = HubInteractionCenter(Transport(emptyList()), connection, backgroundScope)

        connection.events.emit(InteractionEvent(withChannel))
        connection.events.emit(InteractionEvent(withoutChannel))
        runCurrent()

        connection.events.emit(InteractionEvent(withChannel.copy(messagePreview = null)))
        connection.events.emit(InteractionEvent(withoutChannel.copy(messagePreview = null)))
        runCurrent()

        val degradedWithChannel = center.pending.value.first { it.id == "ix-live-ch" }
        assertEquals("lark", degradedWithChannel.degradedPreviewChannel)
        assertTrue(degradedWithChannel.requiresReview)
        assertFalse(degradedWithChannel.hasReviewableGatedCommandBody)
        assertFalse(
            AnswerBuilder.build(
                degradedWithChannel, AnswerAction.Allow, AnswerDraft(), AnswerContext(entry = AnswerEntry.Conversation),
            ).allowed,
        )

        val degradedWithoutChannel = center.pending.value.first { it.id == "ix-live-noch" }
        assertEquals("", degradedWithoutChannel.degradedPreviewChannel)
        assertTrue(degradedWithoutChannel.requiresReview)
        assertFalse(degradedWithoutChannel.hasReviewableGatedCommandBody)
        assertFalse(
            AnswerBuilder.build(
                degradedWithoutChannel, AnswerAction.Allow, AnswerDraft(), AnswerContext(entry = AnswerEntry.Conversation),
            ).allowed,
        )
    }

    @Test fun snapshotRefreshDroppingPreviewPreservesDegradationAcrossRepeatedRefreshes() = runTest {
        val withChannel = gatedCardWithPreview("ix-snap-ch", channel = "lark")
        val withoutChannel = gatedCardWithPreview("ix-snap-noch", channel = null)
        val transport = Transport(listOf(withChannel, withoutChannel))
        val connection = Connection()
        val center = HubInteractionCenter(transport, connection, backgroundScope)

        center.refresh()
        runCurrent()
        assertEquals(2, center.pending.value.size)

        // First refresh drops message_preview; second refresh repeats the stripped snapshot.
        transport.pending = listOf(
            withChannel.copy(messagePreview = null),
            withoutChannel.copy(messagePreview = null),
        )
        center.refresh()
        center.refresh()
        runCurrent()

        for (id in listOf("ix-snap-ch", "ix-snap-noch")) {
            val degraded = center.pending.value.first { it.id == id }
            assertNotNull("degradedPreviewChannel must be preserved for $id", degraded.degradedPreviewChannel)
            assertTrue(degraded.requiresReview)
            assertFalse(degraded.hasReviewableGatedCommandBody)
            assertFalse(
                "Conversation Allow must fail closed after snapshot refresh for $id",
                AnswerBuilder.build(
                    degraded, AnswerAction.Allow, AnswerDraft(), AnswerContext(entry = AnswerEntry.Conversation),
                ).allowed,
            )
        }
        assertEquals("lark", center.pending.value.first { it.id == "ix-snap-ch" }.degradedPreviewChannel)
        assertEquals("", center.pending.value.first { it.id == "ix-snap-noch" }.degradedPreviewChannel)
    }

    private class Connection : HubConnection {
        override val state = MutableStateFlow(ConnectionState.WaitingForNetwork)
        override val events = MutableSharedFlow<ServerEvent>()
        override fun reconnect() = Unit
        override fun send(message: JsonObject): Boolean = true
    }

    private class Transport(var pending: List<Interaction>) : ChatTransport {
        override suspend fun machines() = listOf(Machine("mac"))
        override suspend fun sessions() = emptyList<Session>()
        override suspend fun items(session: SessionKey, query: ItemsQuery): ItemsResponse = error("Unexpected items request")
        override suspend fun interactions() = pending
        override suspend fun resolve(id: String, resolution: Resolution) = Unit
        override suspend fun image(session: SessionKey, itemId: String) = byteArrayOf()
        override suspend fun fullItem(session: SessionKey, itemId: String) = Item(itemId)
    }
}
