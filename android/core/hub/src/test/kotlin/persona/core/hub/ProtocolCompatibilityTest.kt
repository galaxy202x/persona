package persona.core.hub

import kotlinx.coroutines.runBlocking
import okhttp3.MediaType.Companion.toMediaType
import okhttp3.Request
import okhttp3.RequestBody.Companion.toRequestBody
import okhttp3.ResponseBody.Companion.toResponseBody
import okhttp3.mockwebserver.MockResponse
import persona.core.hub.ProtocolCompatibilityMockServer as MockWebServer
import org.junit.Assert.*
import org.junit.Test
import persona.core.contracts.JsonCodec
import persona.core.contracts.Session
import okio.Buffer

class ProtocolCompatibilityTest {
    @Test fun baselineHttpAcceptsTheCanonicalClientIdentityAndOperationHeaders() = runBlocking {
        MockWebServer().use { server ->
            server.enqueue(MockResponse().setBody("""{"session_id":"test-session","started_by_persona":true}"""))
            HubHttpClient(null, null, "1").use { hub ->
                val id = "00000000-0000-4000-8000-000000000001"
                val request = Request.Builder().url(server.url("/api/v1/sessions/test-machine/test-session/messages"))
                    .header("X-Persona-Op-Id", id)
                    .post("""{"text":"<persona-context kind=\"workspace\" title=\"Project\" url=\"\" machine=\"test-machine\" cwd=\"/workspace\">Notes</persona-context>","client_msg_id":"$id"}""".toRequestBody("application/json".toMediaType())).build()
                val response = hub.client.newCall(request).awaitResponse().use { JsonCodec.decodeFromString<Session>(it.body!!.string()) }
                assertTrue(response.startedByPersona)
                val sent = server.takeRequest()
                assertEquals("android/1", sent.getHeader("X-Persona-Client"))
                assertNull(sent.getHeader("X-Jarvis-Client"))
                assertEquals(id, sent.getHeader("X-Persona-Op-Id"))
                assertNull(sent.getHeader("X-Jarvis-Op-Id"))
                val body = sent.body.readUtf8()
                assertTrue(body.contains("<persona-context"))
                assertFalse(body.contains("<jarvis-context"))
            }
        }
    }

    @Test fun theComposerSubmissionSendsCanonicalMarkupAndHeaders() = runBlocking {
        val id = "00000000-0000-4000-8000-000000000001"
        val scope = persona.core.contracts.HubScope("test-hub", "generation")
        val transport = object : persona.core.contracts.api.MessageTransport {
            override val readyToSend = kotlinx.coroutines.flow.MutableStateFlow(true)
            override val supportsClientOps = true
            override suspend fun send(request: persona.core.contracts.api.MessageRequest): persona.core.contracts.api.MessageTransportResult = error("The composer owns submission")
        }
        var sent = ""
        val composer = HttpChatComposerService(scope, transport, request = { _, body, headers ->
            sent = Buffer().also(body::writeTo).readUtf8()
            assertEquals(id, headers["X-Persona-Op-Id"])
            assertNull(headers["X-Jarvis-Op-Id"])
            okhttp3.Response.Builder().request(Request.Builder().url("http://localhost/").build())
                .protocol(okhttp3.Protocol.HTTP_1_1).code(200).message("OK")
                .body("{}".toResponseBody()).build()
        })
        composer.send(persona.core.contracts.api.MessageRequest(scope, persona.core.contracts.SessionKey("test-machine", "test-session"),
            "<persona-context kind=\"workspace\" title=\"Project\" url=\"\" machine=\"test-machine\" cwd=\"/workspace\">Notes</persona-context>",
            "00000000-0000-4000-8000-000000000001"))
        assertTrue(sent.contains("<persona-context"))
        assertFalse(sent.contains("<jarvis-context"))
    }
}
