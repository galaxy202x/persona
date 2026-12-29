package persona.core.contracts

import kotlinx.serialization.encodeToString
import kotlinx.serialization.json.buildJsonObject
import kotlinx.serialization.json.put
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertNull
import org.junit.Assert.assertTrue
import org.junit.Test
import persona.core.contracts.api.AssistantDirectionClearFeature
import persona.core.contracts.api.ConversationSwitchState
import persona.core.contracts.api.DirectionClearRequest
import persona.core.contracts.api.DirectionClearResponse
import persona.core.contracts.api.DirectionClearTurn
import persona.core.contracts.api.HubManager
import persona.core.contracts.api.ManagerRoster
import persona.core.contracts.api.targetSupportsDirectionClear

class DirectionClearWireTest {
    @Test fun conversationSwitchStateParsesDirectionClearAndDefaultsFalse() {
        val enabled = JsonCodec.decodeFromString<ConversationSwitchState>(
            """{"enabled":true,"epoch":4,"supervision_required":true,"direction_clear":true}""",
        )
        assertEquals(
            ConversationSwitchState(enabled = true, epoch = 4, supervisionRequired = true, directionClear = true),
            enabled,
        )

        val omitted = JsonCodec.decodeFromString<ConversationSwitchState>(
            """{"enabled":true,"epoch":2}""",
        )
        assertFalse(omitted.directionClear)
        assertEquals(2L, omitted.epoch)
    }

    @Test fun directionClearRequestSerializesSnakeCaseWireFields() {
        val initial = DirectionClearRequest(
            machineId = "mac-1",
            operationId = "op-1",
            expectedEpoch = 3L,
        )
        assertEquals(
            buildJsonObject {
                put("machine_id", "mac-1")
                put("operation_id", "op-1")
                put("expected_epoch", 3L)
            },
            JsonCodec.parseToJsonElement(JsonCodec.encodeToString(initial)),
        )

        val confirmed = initial.copy(confirmationToken = "tok-abc")
        assertEquals(
            buildJsonObject {
                put("machine_id", "mac-1")
                put("operation_id", "op-1")
                put("expected_epoch", 3L)
                put("confirmation_token", "tok-abc")
            },
            JsonCodec.parseToJsonElement(JsonCodec.encodeToString(confirmed)),
        )
    }

    @Test fun directionClearResponseDecodesAcceptedPendingAndRefusedPayloads() {
        val accepted = JsonCodec.decodeFromString<DirectionClearResponse>(
            """{
                "operation_id":"op-1",
                "epoch":5,
                "phase":"accepted",
                "history":"logical:seg-2",
                "clear_floor_at":"2026-12-29T06:00:00Z",
                "clear_floor_seq":42
            }""",
        )
        assertEquals("op-1", accepted.operationId)
        assertEquals(5L, accepted.epoch)
        assertEquals(DirectionClearResponse.PHASE_ACCEPTED, accepted.phase)
        assertEquals("logical:seg-2", accepted.history)
        assertEquals("2026-12-29T06:00:00Z", accepted.clearFloorAt)
        assertEquals(42, accepted.clearFloorSeq)

        val confirm = JsonCodec.decodeFromString<DirectionClearResponse>(
            """{
                "operation_id":"op-1",
                "epoch":4,
                "code":"segment_confirmation_required",
                "message":"Turn still running",
                "confirmation_token":"tok-1",
                "state":{"status":"working","turn_id":"turn-99","expires_at":"2026-12-29T06:01:00Z"}
            }""",
        )
        assertEquals(DirectionClearResponse.CODE_CONFIRMATION_REQUIRED, confirm.code)
        assertEquals("tok-1", confirm.confirmationToken)
        assertEquals(
            DirectionClearTurn(status = "working", turnId = "turn-99", expiresAt = "2026-12-29T06:01:00Z"),
            confirm.state,
        )

        val signedOut = JsonCodec.decodeFromString<DirectionClearResponse>(
            """{"operation_id":"op-2","code":"segment_clear_not_logged_in","message":"Sign in to codex","launcher":"codex"}""",
        )
        assertEquals(DirectionClearResponse.CODE_NOT_LOGGED_IN, signedOut.code)
        assertEquals("codex", signedOut.launcher)
        assertNull(signedOut.state)
    }

    @Test fun targetSupportsDirectionClearRespectsPerManagerCapabilitiesAndOnlineState() {
        val manager = JsonCodec.decodeFromString<HubManager>(
            """{"id":"work","name":"Work","online":true,"assistant_direction_clear":true}""",
        )
        assertEquals(true, manager.assistantDirectionClear)

        val roster = ManagerRoster(
            managers = listOf(
                HubManager(id = "assistant", name = "Default", online = true, isDefault = true, assistantDirectionClear = null),
                HubManager(id = "work", name = "Work", online = true, assistantDirectionClear = true),
                HubManager(id = "offline", name = "Offline", online = false, assistantDirectionClear = true),
                HubManager(id = "legacy", name = "Legacy", online = true, assistantDirectionClear = false),
                HubManager(id = "unknown", name = "Unknown", online = true, assistantDirectionClear = null),
            ),
            defaultId = "assistant",
        )
        val features = listOf(AssistantDirectionClearFeature)
        assertTrue(targetSupportsDirectionClear(features, "assistant", "assistant", roster))
        assertTrue(targetSupportsDirectionClear(features, null, "assistant", roster))
        assertTrue(targetSupportsDirectionClear(features, "work", "assistant", roster))
        assertFalse(targetSupportsDirectionClear(features, "offline", "assistant", roster))
        assertFalse(targetSupportsDirectionClear(features, "legacy", "assistant", roster))
        assertFalse(targetSupportsDirectionClear(features, "unknown", "assistant", roster))
        assertFalse(targetSupportsDirectionClear(emptyList(), "assistant", "assistant", roster))
        assertTrue(targetSupportsDirectionClear(emptyList(), "work", "assistant", roster))
    }
}
