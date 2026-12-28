package persona.core.hub

import kotlinx.coroutines.runBlocking
import kotlinx.serialization.json.jsonPrimitive
import okhttp3.MediaType.Companion.toMediaType
import okhttp3.Request
import okhttp3.RequestBody.Companion.toRequestBody
import okhttp3.ResponseBody.Companion.toResponseBody
import org.junit.Assert.assertEquals
import org.junit.Assert.assertNotSame
import org.junit.Assert.assertSame
import org.junit.Assert.assertTrue
import org.junit.Test

class HubHttpClientMainPoolTest {
    @Test fun defaultMainKeepAliveIsShorterThanHubIdleTimeout() {
        assertTrue(
            "main pool keep-alive should stay well below the hub's 120 s IdleTimeout",
            HubHttpClient.MAIN_KEEP_ALIVE_MILLIS in 1_000L..90_000L,
        )
    }

    @Test fun mainPoolUsesDedicatedPoolAndEvictsAfterKeepAlive() = runBlocking {
        LoopbackHub(hubId = "test-hub").use { hub ->
            HubHttpClient("test-hub", null, "test", keepAliveMillis = 200L).use { http ->
                assertSame(http.mainConnectionPool, http.client.connectionPool)
                assertNotSame(http.healthConnectionPool, http.client.connectionPool)

                val url = hub.endpoint("lan").baseUrl().hubUrl("/api/v1/health")
                http.client.newCall(Request.Builder().url(url).build()).awaitResponse().use { response ->
                    assertTrue(response.isSuccessful)
                }
                assertEquals(0, http.healthConnectionPool.connectionCount())
                eventually(millis = 3_000) { http.mainConnectionPool.connectionCount() == 0 }
            }
        }
    }

    @Test fun evictConnectionsClearsBothMainAndHealthPools() = runBlocking {
        LoopbackHub(hubId = "test-hub").use { hub ->
            HubHttpClient("test-hub", null, "test", healthKeepAliveMillis = 30_000L, keepAliveMillis = 60_000L).use { http ->
                val endpoint = hub.endpoint("lan")
                http.health(endpoint)
                http.client.newCall(Request.Builder().url(endpoint.baseUrl().hubUrl("/api/v1/health")).build())
                    .awaitResponse().use { assertTrue(it.isSuccessful) }

                assertEquals(1, http.healthConnectionPool.connectionCount())
                assertEquals(1, http.mainConnectionPool.connectionCount())

                http.evictConnections()
                eventually(millis = 3_000) {
                    http.healthConnectionPool.connectionCount() == 0 && http.mainConnectionPool.connectionCount() == 0
                }
            }
        }
    }

    @Test fun updateNetworkEvictsStaleMainPoolConnections() = runBlocking {
        LoopbackHub(hubId = "test-hub").use { hub ->
            val endpoint = hub.endpoint("lan")
            HubHttpClient("test-hub", null, "test", keepAliveMillis = 60_000L).use { http ->
                val connection = OkHttpHubConnection(
                    config = HubConnectionConfig(
                        hubId = "test-hub",
                        fingerprint = null,
                        token = "token",
                        endpoints = listOf(endpoint),
                        version = "test",
                    ),
                    http = http,
                    initialNetwork = HubNetwork(id = "wifi-1", available = true, homeWifi = true),
                )
                try {
                    http.client.newCall(Request.Builder().url(endpoint.baseUrl().hubUrl("/api/v1/health")).build())
                        .awaitResponse().use { assertTrue(it.isSuccessful) }
                    assertEquals(1, http.mainConnectionPool.connectionCount())

                    connection.updateNetwork(HubNetwork(id = "cell-1", available = false))
                    eventually(millis = 3_000) { http.mainConnectionPool.connectionCount() == 0 }
                } finally {
                    connection.close()
                }
            }
        }
    }

    @Test fun clientForReadTimeoutReusesDerivedClientAndSharesMainPool() {
        HubHttpClient("test-hub", null, "test").use { http ->
            val connection = OkHttpHubConnection(
                config = HubConnectionConfig(
                    hubId = "test-hub",
                    fingerprint = null,
                    token = "token",
                    endpoints = emptyList(),
                    version = "test",
                ),
                http = http,
                initialNetwork = HubNetwork(id = "net", available = false),
            )
            try {
                assertSame(http.client, connection.clientForReadTimeout(null))
                val slow1 = connection.clientForReadTimeout(30L)
                val slow2 = connection.clientForReadTimeout(30L)
                val slower = connection.clientForReadTimeout(45L)

                assertSame(slow1, slow2)
                assertNotSame(http.client, slow1)
                assertNotSame(slow1, slower)
                assertEquals(30_000, slow1.readTimeoutMillis)
                assertEquals(45_000, slower.readTimeoutMillis)
                assertSame(http.mainConnectionPool, slow1.connectionPool)
                assertSame(http.mainConnectionPool, slower.connectionPool)
            } finally {
                connection.close()
            }
        }
    }

    @Test fun boundedInboxJsonSkipsLeadingWhitespace() {
        val jsonType = "application/json".toMediaType()
        val parsed = BoundedInboxJson.read(" \t\r\n{\"ok\":true}".toResponseBody(jsonType)) {}
        assertEquals("true", parsed["ok"]?.jsonPrimitive?.content)

        val empty = BoundedInboxJson.read(" \t\r\n".toResponseBody(jsonType)) {}
        assertTrue(empty.isEmpty())
    }
}
