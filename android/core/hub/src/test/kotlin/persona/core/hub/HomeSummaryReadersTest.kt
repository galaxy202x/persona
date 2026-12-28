package persona.core.hub

import kotlinx.coroutines.runBlocking
import okhttp3.mockwebserver.MockResponse
import org.junit.Assert.*
import org.junit.Test
import persona.core.contracts.api.HighlightTier
import persona.core.contracts.api.HighlightReason
import persona.core.contracts.api.KnowledgeOverview

class HomeSummaryReadersTest {
    @Test fun targetedReadsPreserveOrderAndDistinguishCountingFromZero() = runBlocking {
        ProtocolCompatibilityMockServer().use { server ->
            HubHttpClient("fixture", null, "test").use { hub ->
                val api = HttpAssistantManagement(server.url("/").toString(), "test-token", hub.client).forManager("work")
                server.enqueue(MockResponse().setBody("""
                    {"groups":[{"kind":"future"}, {"kind":"focused","items":[
                      {"machine_id":"desk","session_id":"b","reason_code":"recent_msg",
                       "summary":{"machine_id":"desk","session_id":"b","title":"Review draft"}},
                      {"machine_id":"desk","session_id":"b"},
                      {"machine_id":"desk","session_id":"a","reason_code":"new_reason"}
                    ]},{"kind":"recent_quiet","default_folded":true,"items":[]}]}
                """.trimIndent()))
                val groups = api.agentHighlights()
                val request = server.takeRequest()
                assertEquals("/api/v1/agents/highlights", request.requestUrl?.encodedPath)
                assertEquals("work", request.getHeader(ManagerHeader))
                assertEquals(listOf(HighlightTier.Focused, HighlightTier.Recent), groups.map { it.tier })
                assertTrue(groups.last().folded)
                val rows = groups.first().rows
                assertEquals(listOf("b", "a"), rows.map { it.key.sessionId })
                assertEquals("Review draft", rows.first().summary?.title)
                assertEquals(HighlightReason.Unknown, rows.last().reason)
                server.enqueue(MockResponse().setBody("""{"entries":{"total":0},"counts_pending":true}"""))
                assertNull(api.knowledgeOverview().total)
                server.takeRequest().let {
                    assertEquals("/api/v1/kb/stats", it.requestUrl?.encodedPath)
                    assertEquals("work", it.getHeader(ManagerHeader))
                }
                server.enqueue(MockResponse().setBody("""{"entries":{"total":0,"docs":0},"disk":{"bytes":200}}"""))
                assertEquals(KnowledgeOverview(0, 0, null, 200), api.knowledgeOverview())
            }
        }
    }
}
