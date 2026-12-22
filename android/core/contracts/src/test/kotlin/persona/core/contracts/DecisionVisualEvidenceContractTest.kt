package persona.core.contracts

import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertNotNull
import org.junit.Assert.assertNull
import org.junit.Assert.assertTrue
import org.junit.Test
import persona.core.contracts.generated.TodoCardLinkKind

class DecisionVisualEvidenceContractTest {
    @Test
    fun todoAskDecodesFullVisualEvidence() {
        val raw = """
            {
              "asked_at": "2026-12-22T08:15:30.123456Z",
              "question": "Approve the new settings layout?",
              "options": [
                {"label": "Approve", "summary": "Ship the layout"}
              ],
              "visual_evidence": {
                "screenshots": [
                  {
                    "label": "After",
                    "caption": "Compact header on mobile",
                    "img_key": "img_v3_abc",
                    "preview_url": "https://example.com/preview.png",
                    "image_url": "/api/v1/todos/todo_1/images/decision-2026-12-22T08:15:30.123456Z-0",
                    "unavailable": false
                  },
                  {
                    "label": "Blocked capture",
                    "unavailable": true,
                    "rejected_reason": "file_too_large"
                  }
                ],
                "metrics": [
                  {
                    "metric": "First paint",
                    "before": "420ms",
                    "after": "280ms",
                    "delta": "-33%",
                    "status": "improved"
                  },
                  {
                    "metric": "Bundle size",
                    "before": "1.2MB",
                    "after": "1.2MB",
                    "status": "unchanged"
                  }
                ],
                "links": [
                  {
                    "label": "Preview build",
                    "url": "https://example.com/build/42",
                    "kind": "preview"
                  }
                ]
              }
            }
        """.trimIndent()

        val ask = JsonCodec.decodeFromString(TodoAsk.serializer(), raw)
        val evidence = ask.visualEvidence
        assertNotNull(evidence)
        evidence!!
        assertTrue(evidence.hasAny)

        assertEquals(2, evidence.screenshots.size)
        val first = evidence.screenshots[0]
        assertEquals("After", first.label)
        assertEquals("Compact header on mobile", first.caption)
        assertEquals("img_v3_abc", first.imgKey)
        assertEquals("https://example.com/preview.png", first.previewUrl)
        assertEquals("/api/v1/todos/todo_1/images/decision-2026-12-22T08:15:30.123456Z-0", first.imageUrl)
        assertFalse(first.unavailable)
        assertNull(first.rejectedReason)

        val second = evidence.screenshots[1]
        assertEquals("Blocked capture", second.label)
        assertTrue(second.unavailable)
        assertEquals("file_too_large", second.rejectedReason)

        assertEquals(2, evidence.metrics.size)
        assertEquals("First paint", evidence.metrics[0].metric)
        assertEquals("420ms", evidence.metrics[0].before)
        assertEquals("280ms", evidence.metrics[0].after)
        assertEquals("-33%", evidence.metrics[0].delta)
        assertEquals("improved", evidence.metrics[0].status)
        assertNull(evidence.metrics[1].delta)

        assertEquals(1, evidence.links.size)
        assertEquals("Preview build", evidence.links[0].label)
        assertEquals("https://example.com/build/42", evidence.links[0].url)
        assertEquals(TodoCardLinkKind.Preview, evidence.links[0].kind)
    }

    @Test
    fun todoAskDefaultsVisualEvidenceSafelyForLegacyAndEmptyPayloads() {
        val legacy = JsonCodec.decodeFromString(
            TodoAsk.serializer(),
            """{"asked_at":"2026-12-22T08:00:00Z","question":"Ship it?"}""",
        )
        assertNull(legacy.visualEvidence)

        val empty = JsonCodec.decodeFromString(
            TodoAsk.serializer(),
            """{"asked_at":"2026-12-22T08:00:00Z","visual_evidence":{}}""",
        )
        val emptyEvidence = empty.visualEvidence
        assertNotNull(emptyEvidence)
        assertFalse(emptyEvidence!!.hasAny)
        assertTrue(emptyEvidence.screenshots.isEmpty())
        assertTrue(emptyEvidence.metrics.isEmpty())
        assertTrue(emptyEvidence.links.isEmpty())

        val minimalShot = JsonCodec.decodeFromString(
            TodoAsk.serializer(),
            """{"visual_evidence":{"screenshots":[{}],"metrics":[{}],"future_field":true}}""",
        )
        val shot = minimalShot.visualEvidence!!.screenshots.single()
        assertNull(shot.label)
        assertNull(shot.caption)
        assertNull(shot.imageUrl)
        assertNull(shot.previewUrl)
        assertNull(shot.imgKey)
        assertFalse(shot.unavailable)
        assertNull(shot.rejectedReason)

        val metric = minimalShot.visualEvidence!!.metrics.single()
        assertEquals("", metric.metric)
        assertEquals("", metric.before)
        assertEquals("", metric.after)
        assertNull(metric.delta)
        assertNull(metric.status)
    }

    @Test
    fun parseDecisionImagePathAcceptsValidTodoAndTaskRoutes() {
        val todoRoute = parseDecisionImagePath(
            "/api/v1/todos/todo_abc/images/decision-2026-12-22T08:15:30.123456789Z-0",
            expectedTodoId = "todo_abc",
        )
        assertNotNull(todoRoute)
        assertEquals("todos", todoRoute!!.domain)
        assertEquals("todo_abc", todoRoute.todoId)
        assertEquals("decision-2026-12-22T08:15:30.123456789Z-0", todoRoute.imageId)
        assertNull(todoRoute.manager)

        val taskRouteWithManager = parseDecisionImagePath(
            "/api/v1/tasks/todo_abc/images/decision-2026-12-22T08:15:30Z-2?manager=work-hub",
            expectedTodoId = "todo_abc",
        )
        assertNotNull(taskRouteWithManager)
        assertEquals("tasks", taskRouteWithManager!!.domain)
        assertEquals("decision-2026-12-22T08:15:30Z-2", taskRouteWithManager.imageId)
        assertEquals("work-hub", taskRouteWithManager.manager)
    }

    @Test
    fun parseDecisionImagePathRejectsInvalidOrForeignRoutes() {
        val validId = "todo_abc"
        val validImage = "decision-2026-12-22T08:15:30Z-0"
        assertNull(parseDecisionImagePath(null, validId))
        assertNull(parseDecisionImagePath("", validId))
        // Foreign todo ID
        assertNull(parseDecisionImagePath("/api/v1/todos/todo_other/images/$validImage", validId))
        // Absolute URL
        assertNull(parseDecisionImagePath("https://hub.example/api/v1/todos/$validId/images/$validImage", validId))
        // Path traversal / double slash / backslash
        assertNull(parseDecisionImagePath("/api/v1/todos/../$validId/images/$validImage", validId))
        assertNull(parseDecisionImagePath("//api/v1/todos/$validId/images/$validImage", validId))
        assertNull(parseDecisionImagePath("/api/v1/todos/$validId/images\\$validImage", validId))
        // Invalid calendar date (Feb 30) and pre-1970 year
        assertNull(parseDecisionImagePath("/api/v1/todos/$validId/images/decision-2026-02-30T08:15:30Z-0", validId))
        assertNull(parseDecisionImagePath("/api/v1/todos/$validId/images/decision-1969-12-31T23:59:59Z-0", validId))
        // Leading zero index (including Z-00)
        assertNull(parseDecisionImagePath("/api/v1/todos/$validId/images/decision-2026-12-22T08:15:30Z-00", validId))
        assertNull(parseDecisionImagePath("/api/v1/todos/$validId/images/decision-2026-12-22T08:15:30Z-01", validId))
        // Trailing empty query, percent-encoded manager, and leading/trailing whitespace
        assertNull(parseDecisionImagePath("/api/v1/todos/$validId/images/$validImage?", validId))
        assertNull(parseDecisionImagePath("/api/v1/todos/$validId/images/$validImage?manager=%61lpha", validId))
        assertNull(parseDecisionImagePath(" /api/v1/todos/$validId/images/$validImage", validId))
        assertNull(parseDecisionImagePath("/api/v1/todos/$validId/images/$validImage ", validId))
        // Unknown or malformed query param
        assertNull(parseDecisionImagePath("/api/v1/todos/$validId/images/$validImage?token=leak", validId))
        assertNull(parseDecisionImagePath("/api/v1/todos/$validId/images/$validImage?manager=UPPER", validId))
        // Non-decision image ID
        assertNull(parseDecisionImagePath("/api/v1/todos/$validId/images/img-1", validId))
        // Dot or overlong todo ID (>64 chars)
        assertNull(parseDecisionImagePath("/api/v1/todos/todo.bad/images/$validImage", "todo.bad"))
        val tooLongId = "t" + "a".repeat(64)
        assertNull(parseDecisionImagePath("/api/v1/todos/$tooLongId/images/$validImage", tooLongId))
        // Non-ASCII digits (Arabic-Indic digit)
        assertNull(parseDecisionImagePath("/api/v1/todos/$validId/images/decision-2026-12-22T08:15:30Z-٠", validId))
        // Overflowing index beyond safe integer range
        assertNull(parseDecisionImagePath("/api/v1/todos/$validId/images/decision-2026-12-22T08:15:30Z-99999999999999999999", validId))
    }
}
