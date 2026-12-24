package persona.core.contracts

import kotlinx.serialization.json.jsonObject
import kotlinx.serialization.json.jsonPrimitive
import org.junit.Assert.assertEquals
import org.junit.Assert.assertNull
import org.junit.Test
import persona.core.contracts.api.CoreTaskDetail

class StartFailureWireTest {
    @Test
    fun legacyTodoDecodesFailedStartSupersessionAndOlderRowsOmitIt() {
        val covered = JsonCodec.decodeFromString<Todo>(
            """{"id":"covered","done_at":"2026-12-24T08:00:00Z","start_error":"retry failed","failed_start_superseded":true}""",
        )
        val initial = JsonCodec.decodeFromString<Todo>(
            """{"id":"initial","done_at":"2026-12-24T08:00:00Z","start_error":"initial failed","failed_start_superseded":false}""",
        )
        val older = JsonCodec.decodeFromString<Todo>("""{"id":"older","start_error":"legacy failure"}""")

        assertEquals(true, covered.failedStartSuperseded)
        assertEquals(false, initial.failedStartSuperseded)
        assertNull(older.failedStartSuperseded)
        assertEquals("retry failed", covered.startError)
    }

    @Test
    fun coreDetailKeepsFlatSupersessionAndDiagnosticTogether() {
        val raw = """{"task":{"id":"task-1","manager":"assistant","title":"Review","phase":"idle",
            "updated_at":"2026-12-24T09:00:00Z","done_at":"2026-12-24T08:00:00Z","failed_start_superseded":true,
            "notes":"","created_at":"2026-12-24T07:00:00Z","quiet":false,"start_error":"cached retry failure"},
            "criteria":[],"rounds":[],"decisions":[]}"""
        val detail = JsonCodec.decodeFromString<CoreTaskDetail>(raw)

        assertEquals(true, detail.task.summary.failedStartSuperseded)
        assertEquals("cached retry failure", detail.task.content.startError)
        val encoded = JsonCodec.encodeToJsonElement(CoreTaskDetail.serializer(), detail).jsonObject
        assertEquals(
            "true",
            encoded.getValue("task").jsonObject.getValue("failed_start_superseded").jsonPrimitive.content,
        )
    }
}
