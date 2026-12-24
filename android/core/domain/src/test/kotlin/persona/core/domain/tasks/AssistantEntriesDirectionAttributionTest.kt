package persona.core.domain.tasks

import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertTrue
import org.junit.Test
import persona.core.contracts.JsonCodec
import persona.core.contracts.Session
import persona.core.contracts.Todo
import java.time.Instant

/**
 * Direction conversation trays include tasks attributed via `effective_direction_id` / `direction_id` even when
 * `origin` and `supervision.supervisor` point elsewhere (#40070).
 */
class AssistantEntriesDirectionAttributionTest {
    private val at = "2026-12-24T09:00:00Z"
    private val now = Instant.parse(at).toEpochMilli() + 1_000L

    private fun decodeTodo(json: String): Todo = JsonCodec.decodeFromString(Todo.serializer(), json)

    @Test
    fun attributesNeedsUserAndUserCheckByEffectiveDirectionId() {
        val needsUser = decodeTodo(
            """
            {
              "id": "t-needs",
              "title": "Approve rollout",
              "origin": "main",
              "effective_direction_id": "dir-1",
              "created_at": "$at",
              "updated_at": "$at",
              "supervision": {"supervisor": "main", "state": "needs_user"},
              "ask": {"outcome": "decide", "verdict": "Choose rollout option", "asked_at": "$at"}
            }
            """.trimIndent(),
        )
        val userCheck = decodeTodo(
            """
            {
              "id": "t-verify",
              "title": "Verify release",
              "origin": "other-chat",
              "effective_direction_id": "dir-1",
              "created_at": "$at",
              "updated_at": "$at",
              "supervision": {"supervisor": "main", "state": "user_check"},
              "ask": {"verdict": "Please verify", "asked_at": "$at"}
            }
            """.trimIndent(),
        )
        val explicitOnly = decodeTodo(
            """
            {
              "id": "t-explicit",
              "title": "Explicit direction work",
              "origin": "main",
              "direction_id": "dir-2",
              "created_at": "$at",
              "updated_at": "$at",
              "agents": [{"machine_id": "box", "session_id": "worker-1", "linked_at": "$at"}]
            }
            """.trimIndent(),
        )
        val workingSession = Session(
            machineId = "box",
            sessionId = "worker-1",
            title = "Worker",
            cwd = "/work",
            state = "working",
            status = "working",
            updatedAt = at,
        )

        assertTrue(needsUser.belongsToConversation("dir-1"))
        assertTrue(userCheck.belongsToConversation("dir-1"))
        assertFalse(needsUser.belongsToConversation("dir-2"))
        assertTrue(explicitOnly.belongsToConversation("dir-2"))
        assertFalse(explicitOnly.belongsToConversation(""))

        val todos = listOf(needsUser, userCheck, explicitOnly)
        val dir1 = assistantEntries("dir-1", "main", todos, listOf(workingSession), emptyList(), emptyList(), emptyList(), now)
        assertEquals(listOf("task:t-needs", "task:t-verify"), dir1.needsYou.map { it.key })
        assertTrue(dir1.running.isEmpty())

        val dir2 = assistantEntries("dir-2", "main", todos, listOf(workingSession), emptyList(), emptyList(), emptyList(), now)
        assertTrue(dir2.needsYou.isEmpty())
        assertEquals(listOf("task:t-explicit"), dir2.running.map { it.key })
    }
}
