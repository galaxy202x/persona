package persona.core.hub

import kotlinx.coroutines.CompletableDeferred
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.async
import kotlinx.coroutines.flow.MutableStateFlow
import kotlinx.coroutines.runBlocking
import kotlinx.coroutines.withContext
import kotlinx.coroutines.withTimeout
import kotlinx.serialization.json.jsonArray
import kotlinx.serialization.json.jsonObject
import kotlinx.serialization.json.jsonPrimitive
import okhttp3.MediaType.Companion.toMediaType
import okhttp3.OkHttpClient
import okhttp3.Request
import okhttp3.RequestBody.Companion.toRequestBody
import okhttp3.mockwebserver.MockResponse
import okio.Buffer
import org.junit.Assert.assertArrayEquals
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertNull
import org.junit.Assert.assertTrue
import org.junit.Assert.fail
import org.junit.Test
import persona.core.contracts.JsonCodec
import persona.core.contracts.TodoImageUpload
import persona.core.contracts.TodoImagesNotSavedException
import persona.core.contracts.api.RequestManager
import persona.core.hub.ProtocolCompatibilityMockServer as MockWebServer

class HttpTasksApiTodoDetailExtrasTest {
    private fun apiFor(server: MockWebServer): HttpTasksApi {
        val http = OkHttpClient.Builder().retryOnConnectionFailure(false).build()
        return HttpTasksApi({ path, method, body, options ->
            val rb = body?.toString()?.toRequestBody("application/json".toMediaType())
            val req = Request.Builder().url(server.url(path)).method(method, rb).apply {
                options.headers.forEach { (k, v) -> header(k, v) }
            }.build()
            http.newCall(req).execute()
        }, MutableStateFlow(setOf("todo_images")))
    }

    @Test
    fun createTodoWithImagesSendsOpIdAndVerifiesPersistedMetadata() = runBlocking {
        MockWebServer().use { server ->
            val api = apiFor(server)
            // The N-1 hub lacks the Core create route, so the one proven router miss falls back to /todos.
            server.enqueue(MockResponse().setResponseCode(404).setBody("Not Found"))
            server.enqueue(
                MockResponse().setBody(
                    """
                    {
                      "todo": {
                        "id": "t-img-1",
                        "title": "Check UI",
                        "images": [
                          {"id":"img-1","mime":"image/png","width":2,"height":2,"url":"/api/v1/todos/t-img-1/images/img-1","name":"shot.png","size":8}
                        ]
                      }
                    }
                    """.trimIndent(),
                ),
            )
            val created = api.createTodoWithImages(
                title = "Check UI",
                notes = "See shot",
                images = listOf(TodoImageUpload(id = "img-1", mime = "image/png", data = "iVBORw==", name = "shot.png")),
                operationId = "op-123",
            )
            assertEquals("t-img-1", created.id)
            assertEquals(1, created.images.size)

            val primary = server.takeRequest()
            assertEquals("POST", primary.method)
            assertEquals("/api/v1/tasks", primary.path)
            assertEquals("op-123", primary.getHeader("X-Persona-Op-Id"))
            val req = server.takeRequest()
            assertEquals("POST", req.method)
            assertEquals("/api/v1/todos", req.path)
            assertEquals("op-123", req.getHeader("X-Persona-Op-Id"))
            val body = JsonCodec.parseToJsonElement(req.body.readUtf8()).jsonObject
            assertEquals(1, body["images"]?.jsonArray?.size)
            assertEquals("img-1", body["images"]?.jsonArray?.get(0)?.jsonObject?.get("id")?.jsonPrimitive?.content)
            // The rich legacy receipt already proves the images were saved: no detail GET and no DELETE.
            assertEquals(2, server.requestCount)
        }
    }

    @Test
    fun createTodoWithImagesRollsBackWhenOlderHubDropsImages() = runBlocking {
        MockWebServer().use { server ->
            val api = apiFor(server)
            // Older hub accepts POST /todos but ignores images field.
            server.enqueue(MockResponse().setResponseCode(404).setBody("Not Found"))
            server.enqueue(MockResponse().setBody("""{"todo":{"id":"t-drop","title":"Dropped"}}"""))
            // The legacy create receipt already establishes the domain, so compensation goes straight to /todos.
            server.enqueue(MockResponse().setBody("""{"ok":true}"""))
            try {
                api.createTodoWithImages(
                    title = "Dropped",
                    images = listOf(TodoImageUpload(id = "img-1", mime = "image/png", data = "iVBORw==", name = "shot.png")),
                    operationId = "op-drop",
                )
                fail("Expected TodoImagesNotSavedException")
            } catch (e: TodoImagesNotSavedException) {
                assertFalse(e.cleanupFailed)
            }
            val postPrimary = server.takeRequest()
            assertEquals("POST", postPrimary.method)
            assertEquals("/api/v1/tasks", postPrimary.path)
            val postReq = server.takeRequest()
            assertEquals("POST", postReq.method)
            assertEquals("/api/v1/todos", postReq.path)
            val delReq = server.takeRequest()
            assertEquals("DELETE", delReq.method)
            assertEquals("/api/v1/todos/t-drop", delReq.path)
            assertEquals(3, server.requestCount)
        }
    }

    @Test
    fun createTodoWithImagesRollbackTwinFallsBackToTodosWithExplicitOwner() = runBlocking {
        MockWebServer().use { server ->
            val api = apiFor(server)
            // Core accepts the create but its narrow TaskWritten receipt omits images.
            server.enqueue(
                MockResponse().setBody(
                    """{"task":{"id":"t-drop-owner","manager":"mgr-rollback","title":"Dropped"}}""",
                ),
            )
            // Image confirmation reads Core detail once; it also lacks the requested images.
            server.enqueue(
                MockResponse().setBody(
                    """{"task":{"id":"t-drop-owner","manager":"mgr-rollback","title":"Dropped","images":[]}}""",
                ),
            )
            // N-1 hub has no /tasks delete twin: provable router 404 -> one /todos retry.
            server.enqueue(MockResponse().setResponseCode(404).setBody("Not Found"))
            server.enqueue(MockResponse().setBody("""{"ok":true}"""))
            try {
                withContext(RequestManager("mgr-rollback")) {
                    api.createTodoWithImages(
                        title = "Dropped",
                        images = listOf(TodoImageUpload(id = "img-1", mime = "image/png", data = "iVBORw==", name = "shot.png")),
                    )
                }
                fail("Expected TodoImagesNotSavedException")
            } catch (e: TodoImagesNotSavedException) {
                assertFalse(e.cleanupFailed)
            }
            server.takeRequest() // POST /tasks
            val detail = server.takeRequest()
            assertEquals("GET", detail.method)
            assertEquals("/api/v1/tasks/t-drop-owner", detail.path)
            assertEquals("mgr-rollback", detail.getHeader(ManagerHeader))
            val primary = server.takeRequest()
            assertEquals("DELETE", primary.method)
            assertEquals("/api/v1/tasks/t-drop-owner", primary.path)
            assertEquals("mgr-rollback", primary.getHeader(ManagerHeader))
            val legacy = server.takeRequest()
            assertEquals("DELETE", legacy.method)
            assertEquals("/api/v1/todos/t-drop-owner", legacy.path)
            assertEquals("mgr-rollback", legacy.getHeader(ManagerHeader))
            assertEquals(4, server.requestCount)
        }
    }

    @Test
    fun createTodoWithImagesReportsCleanupFailureWhenDeleteFails() = runBlocking {
        MockWebServer().use { server ->
            val api = apiFor(server)
            server.enqueue(MockResponse().setBody("""{"task":{"id":"t-drop-2","title":"Dropped"}}"""))
            server.enqueue(MockResponse().setBody("""{"task":{"id":"t-drop-2","title":"Dropped","images":[]}}"""))
            server.enqueue(MockResponse().setResponseCode(500).setBody("""{"error":"boom"}"""))
            try {
                api.createTodoWithImages(
                    title = "Dropped",
                    images = listOf(TodoImageUpload(id = "img-1", mime = "image/png", data = "iVBORw==")),
                    operationId = "op-drop-2",
                )
                fail("Expected TodoImagesNotSavedException")
            } catch (e: TodoImagesNotSavedException) {
                assertTrue(e.cleanupFailed)
            }
            assertEquals("POST", server.takeRequest().method)
            assertEquals("GET", server.takeRequest().method)
            val cleanup = server.takeRequest()
            assertEquals("DELETE", cleanup.method)
            assertEquals("/api/v1/tasks/t-drop-2", cleanup.path)
            // A 500 is a business/server failure and must not be replayed at the legacy prefix.
            assertEquals(3, server.requestCount)
        }
    }

    @Test
    fun createTodoWithImagesDoesNotDeleteWhenDetailConfirmationIsUncertain() = runBlocking {
        MockWebServer().use { server ->
            val api = apiFor(server)
            server.enqueue(MockResponse().setBody("""{"task":{"id":"t-uncertain","title":"Maybe saved"}}"""))
            server.enqueue(MockResponse().setResponseCode(500).setBody("""{"error":"detail unavailable"}"""))
            try {
                api.createTodoWithImages(
                    title = "Maybe saved",
                    images = listOf(TodoImageUpload(id = "img-1", mime = "image/png", data = "iVBORw==")),
                    operationId = "op-uncertain",
                )
                fail("Expected the uncertain detail read to abort compensation")
            } catch (e: java.io.IOException) {
                assertTrue(e.message.orEmpty().contains("confirm uploaded images"))
            }
            assertEquals("POST", server.takeRequest().method)
            assertEquals("GET", server.takeRequest().method)
            // No compensating DELETE: the create may actually have persisted the images.
            assertEquals(2, server.requestCount)
        }
    }

    @Test
    fun todoImageBytesReadsBinaryPayloadWithManagerHeader() = runBlocking {
        MockWebServer().use { server ->
            val api = apiFor(server)
            val png = byteArrayOf(0x89.toByte(), 0x50, 0x4E, 0x47, 0x0D, 0x0A, 0x1A, 0x0A)
            server.enqueue(
                MockResponse()
                    .addHeader("Content-Type", "image/png")
                    .setBody(Buffer().write(png)),
            )
            val bytes = api.todoImageBytes("t1", "img-1", manager = "mgr-team")
            assertArrayEquals(png, bytes)
            val req = server.takeRequest()
            assertEquals("GET", req.method)
            assertEquals("/api/v1/tasks/t1/images/img-1", req.path)
            assertEquals("mgr-team", req.getHeader(ManagerHeader))
        }
    }

    @Test
    fun todoImageBytesFallsBackToTodosOnceOnRouterMissAndKeepsManagerHeader() = runBlocking {
        MockWebServer().use { server ->
            val api = apiFor(server)
            val png = byteArrayOf(0x89.toByte(), 0x50, 0x4E, 0x47, 0x0D, 0x0A, 0x1A, 0x0A)
            // N-1 hub has no /tasks image route: a codeless plain router 404 before any handler.
            server.enqueue(MockResponse().setResponseCode(404).setBody("Not Found"))
            server.enqueue(
                MockResponse()
                    .addHeader("Content-Type", "image/png")
                    .setBody(Buffer().write(png)),
            )
            val bytes = api.todoImageBytes("t1", "img-1", manager = "mgr-team")
            assertArrayEquals(png, bytes)

            val primary = server.takeRequest()
            assertEquals("/api/v1/tasks/t1/images/img-1", primary.path)
            assertEquals("mgr-team", primary.getHeader(ManagerHeader))
            val legacy = server.takeRequest()
            assertEquals("/api/v1/todos/t1/images/img-1", legacy.path)
            assertEquals("mgr-team", legacy.getHeader(ManagerHeader))
            assertEquals(2, server.requestCount)
        }
    }

    @Test
    fun todoImageBytesHandlerMissingImageIsNeverReplayed() = runBlocking {
        MockWebServer().use { server ->
            val api = apiFor(server)
            server.enqueue(
                MockResponse().setResponseCode(404)
                    .setBody("""{"code":"todo_image_not_found","error":"image not found"}"""),
            )
            try {
                api.todoImageBytes("t1", "missing")
                fail("Expected HubFailure for a handler-level missing image")
            } catch (e: HubFailure) {
                assertEquals(404, e.status)
                assertEquals("todo_image_not_found", e.code)
            }
            val req = server.takeRequest()
            assertEquals("/api/v1/tasks/t1/images/missing", req.path)
            assertEquals(1, server.requestCount)
        }
    }

    @Test
    fun staleDetailResponseDoesNotDowngradeNewerCachedRowOrDetailRevision() = runBlocking {
        MockWebServer().use { server ->
            val api = apiFor(server)
            // 1. Initial Core list returns narrow active row at R2 (updated_at = 02:00:00Z), empty closed page, no Personal module.
            server.enqueue(
                MockResponse()
                    .addHeader(TASKS_OWNER_ROWS_HEADER, "1")
                    .addHeader(TASKS_REVISION_HEADER, "rev-2")
                    .setBody(
                        """
                        {
                          "tasks": [
                            {"id":"t-race","title":"Newer R2","phase":"idle","updated_at":"2026-12-28T02:00:00Z"}
                          ]
                        }
                        """.trimIndent(),
                    ),
            )
            server.enqueue(
                MockResponse()
                    .addHeader(TASKS_OWNER_ROWS_HEADER, "1")
                    .setBody("""{"tasks":[]}"""),
            )
            server.enqueue(MockResponse().setResponseCode(404).setBody("Not Found"))
            val initial = api.todoList().todos.single()
            assertEquals("Newer R2", initial.title)
            assertEquals("2026-12-28T02:00:00Z", initial.updatedAt)
            assertTrue(api.todoNeedsDetail(initial))

            // 2. A delayed stale R1 detail response arrives (updated_at = 01:00:00Z).
            server.enqueue(
                MockResponse().setBody(
                    """
                    {
                      "task": {
                        "id": "t-race",
                        "title": "Stale R1",
                        "notes": "Stale R1 notes",
                        "phase": "idle",
                        "updated_at": "2026-12-28T01:00:00Z"
                      }
                    }
                    """.trimIndent(),
                ),
            )
            val staleDetail = api.todo("t-race")
            assertNull(staleDetail)

            // 3. Cached R2 row and detailNeeds check MUST NOT be downgraded to R1.
            assertTrue(api.todoNeedsDetail(initial))
            // Revision probe returns 304, serving cachedTodoList; Personal remains 404.
            server.enqueue(
                MockResponse()
                    .setResponseCode(304)
                    .addHeader(TASKS_REVISION_HEADER, "rev-2"),
            )
            server.enqueue(MockResponse().setResponseCode(404).setBody("Not Found"))
            val afterNotModified = api.todoList().todos.single()
            assertEquals("Newer R2", afterNotModified.title)
            assertEquals("2026-12-28T02:00:00Z", afterNotModified.updatedAt)
            assertEquals("", afterNotModified.notes)
            assertTrue(api.todoNeedsDetail(afterNotModified))
        }
    }

    @Test
    fun boundedEnrichmentStaleDetailDoesNotDowngradeNewerListRow() = runBlocking {
        MockWebServer().use { server ->
            val api = apiFor(server)
            // Core active list returns a newer R2 row with ask_pending=true (triggering bounded detail enrichment).
            server.enqueue(
                MockResponse()
                    .addHeader(TASKS_OWNER_ROWS_HEADER, "1")
                    .addHeader(TASKS_REVISION_HEADER, "rev-2")
                    .setBody(
                        """
                        {
                          "tasks": [
                            {"id":"t-enrich","title":"Newer R2","phase":"needs_you","ask_pending":true,"updated_at":"2026-12-28T02:00:00Z"}
                          ]
                        }
                        """.trimIndent(),
                    ),
            )
            // Closed page empty.
            server.enqueue(
                MockResponse()
                    .addHeader(TASKS_OWNER_ROWS_HEADER, "1")
                    .setBody("""{"tasks":[]}"""),
            )
            // Personal module unavailable.
            server.enqueue(MockResponse().setResponseCode(404).setBody("Not Found"))
            // Bounded detail enrichment returns a stale R1 detail response (updated_at = 01:00:00Z).
            server.enqueue(
                MockResponse().setBody(
                    """
                    {
                      "task": {
                        "id": "t-enrich",
                        "title": "Stale R1",
                        "notes": "Stale R1 notes",
                        "phase": "needs_you",
                        "updated_at": "2026-12-28T01:00:00Z"
                      }
                    }
                    """.trimIndent(),
                ),
            )

            val row = api.todoList().todos.single()
            assertEquals("Newer R2", row.title)
            assertEquals("2026-12-28T02:00:00Z", row.updatedAt)
            assertEquals("", row.notes)
            assertTrue(api.todoNeedsDetail(row))
        }
    }

    @Test
    fun unversionedCoreDetailHydrationInvalidatesImmediatelyWhenCacheAdvances() = runBlocking {
        MockWebServer().use { server ->
            val api = apiFor(server)
            // 1. Initial narrow unversioned Core list row.
            server.enqueue(
                MockResponse()
                    .addHeader(TASKS_OWNER_ROWS_HEADER, "1")
                    .addHeader(TASKS_REVISION_HEADER, "rev-1")
                    .setBody("""{"tasks":[{"id":"t-unv","title":"Unversioned","phase":"idle"}]}"""),
            )
            server.enqueue(MockResponse().addHeader(TASKS_OWNER_ROWS_HEADER, "1").setBody("""{"tasks":[]}"""))
            server.enqueue(MockResponse().setResponseCode(404).setBody("Not Found"))
            val initial = api.todoList().todos.single()
            assertTrue(api.todoNeedsDetail(initial))

            // 2. Unversioned detail GET succeeds -> immediately hydrated for edits.
            server.enqueue(
                MockResponse().setBody("""{"task":{"id":"t-unv","title":"Unversioned","notes":"Old notes","phase":"idle"}}"""),
            )
            val detail = api.todo("t-unv")
            assertEquals("Old notes", detail?.notes)
            assertFalse(api.todoNeedsDetail(detail!!))

            // 3. Subsequent list refresh caches a newer versioned R2 summary -> old unversioned row immediately needs detail!
            server.enqueue(MockResponse().setResponseCode(200).setBody("{}")) // revision changed
            server.enqueue(
                MockResponse()
                    .addHeader(TASKS_OWNER_ROWS_HEADER, "1")
                    .addHeader(TASKS_REVISION_HEADER, "rev-2")
                    .setBody("""{"tasks":[{"id":"t-unv","title":"Versioned R2","phase":"idle","updated_at":"2026-12-28T02:00:00Z"}]}"""),
            )
            server.enqueue(MockResponse().addHeader(TASKS_OWNER_ROWS_HEADER, "1").setBody("""{"tasks":[]}"""))
            server.enqueue(MockResponse().setResponseCode(404).setBody("Not Found"))
            val next = api.todoList().todos.single()
            assertEquals("2026-12-28T02:00:00Z", next.updatedAt)
            assertTrue(api.todoNeedsDetail(detail))
            assertTrue(api.todoNeedsDetail(next))
        }
    }

    @Test
    fun delayedUnversionedNotesPatchRejectedWhenNewerUnversionedSummaryArrives() = runBlocking {
        MockWebServer().use { server ->
            val http = OkHttpClient.Builder().retryOnConnectionFailure(false).build()
            val patchEntered = CompletableDeferred<Unit>()
            val patchRelease = CompletableDeferred<Unit>()
            val api = HttpTasksApi({ path, method, body, options ->
                if (method == "PATCH" && path.contains("/tasks/t-unv")) {
                    patchEntered.complete(Unit)
                    withTimeout(5_000L) { patchRelease.await() }
                }
                val rb = body?.toString()?.toRequestBody("application/json".toMediaType())
                val req = Request.Builder().url(server.url(path)).method(method, rb).apply {
                    options.headers.forEach { (k, v) -> header(k, v) }
                }.build()
                http.newCall(req).execute()
            }, MutableStateFlow(setOf("todo_images")))

            // 1. Load narrow unversioned Core row + hydrate via detail GET.
            server.enqueue(
                MockResponse()
                    .addHeader(TASKS_OWNER_ROWS_HEADER, "1")
                    .addHeader(TASKS_REVISION_HEADER, "rev-1")
                    .setBody("""{"tasks":[{"id":"t-unv","title":"Unversioned","phase":"idle"}]}"""),
            )
            server.enqueue(MockResponse().addHeader(TASKS_OWNER_ROWS_HEADER, "1").setBody("""{"tasks":[]}"""))
            server.enqueue(MockResponse().setResponseCode(404).setBody("Not Found"))
            api.todoList()

            server.enqueue(
                MockResponse().setBody("""{"task":{"id":"t-unv","title":"Unversioned","notes":"Original","phase":"idle"}}"""),
            )
            val hydrated = api.todo("t-unv")!!
            assertFalse(api.todoNeedsDetail(hydrated))

            // 2. Start notes PATCH (blocked before HTTP completes so startCacheVersion is captured at hydration time).
            val patchJob = async(Dispatchers.IO) {
                api.patchTodo("t-unv", title = null, notes = "Stale draft", done = null)
            }
            withTimeout(5_000L) { patchEntered.await() }

            // 3. While PATCH is in flight, a newer unversioned summary arrives in the HTTP cache via todoList().
            server.enqueue(MockResponse().setResponseCode(200).setBody("{}")) // revision changed
            server.enqueue(
                MockResponse()
                    .addHeader(TASKS_OWNER_ROWS_HEADER, "1")
                    .addHeader(TASKS_REVISION_HEADER, "rev-2")
                    .setBody("""{"tasks":[{"id":"t-unv","title":"Remote update","phase":"idle"}]}"""),
            )
            server.enqueue(MockResponse().addHeader(TASKS_OWNER_ROWS_HEADER, "1").setBody("""{"tasks":[]}"""))
            server.enqueue(MockResponse().setResponseCode(404).setBody("Not Found"))
            val newerSummary = api.todoList().todos.single()
            assertEquals("Remote update", newerSummary.title)
            assertTrue(api.todoNeedsDetail(newerSummary))

            // 4. Release the delayed unversioned notes PATCH receipt: MUST NOT re-hydrate stale cache or clobber summary.
            server.enqueue(
                MockResponse().setBody("""{"task":{"id":"t-unv","title":"Unversioned","phase":"idle"}}"""),
            )
            patchRelease.complete(Unit)
            val patchReceipt = withTimeout(5_000L) { patchJob.await() }
            assertTrue(api.todoNeedsDetail(patchReceipt))
            assertTrue(api.todoNeedsDetail(newerSummary))
        }
    }

    @Test
    fun legacyFallbackWritesUseSingleTodosPrefixAcrossConsecutivePatches() = runBlocking {
        MockWebServer().use { server ->
            val api = apiFor(server)
            // Seed t-leg in the Core TASK domain so the first write uses callTasksTwin and hits /tasks -> /todos fallback.
            server.enqueue(
                MockResponse()
                    .addHeader(TASKS_OWNER_ROWS_HEADER, "1")
                    .addHeader(TASKS_REVISION_HEADER, "rev-1")
                    .setBody("""{"tasks":[{"id":"t-leg","title":"Seed","phase":"idle"}]}"""),
            )
            server.enqueue(MockResponse().addHeader(TASKS_OWNER_ROWS_HEADER, "1").setBody("""{"tasks":[]}"""))
            server.enqueue(MockResponse().setResponseCode(404).setBody("Not Found"))
            api.todoList()
            repeat(3) { server.takeRequest() }

            // First PATCH hits /tasks 404 router miss, falls back to /todos, and records LEGACY domain.
            server.enqueue(MockResponse().setResponseCode(404).setBody("Not Found"))
            server.enqueue(
                MockResponse().setBody("""{"todo":{"id":"t-leg","title":"First","notes":"Legacy note"}}"""),
            )
            // Second consecutive PATCH uses LEGACY directly and MUST hit /api/v1/todos/t-leg (not /todos/todos/t-leg).
            server.enqueue(
                MockResponse().setBody("""{"todo":{"id":"t-leg","title":"First","notes":"Second note"}}"""),
            )

            val first = api.patchTodo("t-leg", title = "First", notes = null, done = null)
            assertEquals("First", first.title)
            assertEquals("Legacy note", first.notes)
            assertFalse(api.todoNeedsDetail(first))

            val second = api.patchTodo("t-leg", title = null, notes = "Second note", done = null)
            assertEquals("Second note", second.notes)
            assertFalse(api.todoNeedsDetail(second))

            val req1 = server.takeRequest()
            assertEquals("PATCH", req1.method)
            assertEquals("/api/v1/tasks/t-leg", req1.path)
            val req2 = server.takeRequest()
            assertEquals("PATCH", req2.method)
            assertEquals("/api/v1/todos/t-leg", req2.path)
            val req3 = server.takeRequest()
            assertEquals("PATCH", req3.method)
            assertEquals("/api/v1/todos/t-leg", req3.path)
            assertEquals(6, server.requestCount)
        }
    }

    @Test
    fun patchTodoCheckedAbortsBeforeDispatchWhenBaselineSupersededAndPropagatesRejection() = runBlocking {
        MockWebServer().use { server ->
            val http = OkHttpClient.Builder().retryOnConnectionFailure(false).build()
            val titlePatchEntered = CompletableDeferred<Unit>()
            val titlePatchRelease = CompletableDeferred<Unit>()
            val api = HttpTasksApi({ path, method, body, options ->
                if (method == "PATCH" && path.contains("/tasks/t-chk")) {
                    titlePatchEntered.complete(Unit)
                    withTimeout(5_000L) { titlePatchRelease.await() }
                }
                val rb = body?.toString()?.toRequestBody("application/json".toMediaType())
                val req = Request.Builder().url(server.url(path)).method(method, rb).apply {
                    options.headers.forEach { (k, v) -> header(k, v) }
                }.build()
                http.newCall(req).execute()
            }, MutableStateFlow(setOf("todo_images")))

            // 1. Hydrate unversioned Core row.
            server.enqueue(
                MockResponse()
                    .addHeader(TASKS_OWNER_ROWS_HEADER, "1")
                    .addHeader(TASKS_REVISION_HEADER, "rev-1")
                    .setBody("""{"tasks":[{"id":"t-chk","title":"Initial","phase":"idle"}]}"""),
            )
            server.enqueue(MockResponse().addHeader(TASKS_OWNER_ROWS_HEADER, "1").setBody("""{"tasks":[]}"""))
            server.enqueue(MockResponse().setResponseCode(404).setBody("Not Found"))
            api.todoList()

            server.enqueue(
                MockResponse().setBody("""{"task":{"id":"t-chk","title":"Initial","notes":"Hydrated","phase":"idle"}}"""),
            )
            val hydrated = api.todo("t-chk")!!
            assertFalse(api.todoNeedsDetail(hydrated))

            // 2. Newer unversioned summary supersedes hydrated cache BEFORE patchTodoChecked acquires todoCacheLock.
            server.enqueue(MockResponse().setResponseCode(200).setBody("{}"))
            server.enqueue(
                MockResponse()
                    .addHeader(TASKS_OWNER_ROWS_HEADER, "1")
                    .addHeader(TASKS_REVISION_HEADER, "rev-2")
                    .setBody("""{"tasks":[{"id":"t-chk","title":"Remote newer","phase":"idle"}]}"""),
            )
            server.enqueue(MockResponse().addHeader(TASKS_OWNER_ROWS_HEADER, "1").setBody("""{"tasks":[]}"""))
            server.enqueue(MockResponse().setResponseCode(404).setBody("Not Found"))
            api.todoList()
            val reqCountBeforeAbort = server.requestCount

            // patchTodoChecked MUST abort atomically with TodoDetailStaleException WITHOUT issuing any HTTP PATCH!
            try {
                api.patchTodoChecked(
                    id = "t-chk",
                    title = null,
                    notes = "Stale overwrite",
                    requireHydratedBaseline = hydrated,
                )
                fail("Expected TodoDetailStaleException")
            } catch (e: persona.core.contracts.api.TodoDetailStaleException) {
                assertEquals("t-chk", e.todoId)
            }
            assertEquals(reqCountBeforeAbort, server.requestCount)

            // 3. Delayed unversioned title-only PATCH superseded mid-flight reports accepted=false explicitly.
            val titlePatchJob = async(Dispatchers.IO) {
                api.patchTodoChecked(id = "t-chk", title = "Local title", notes = null)
            }
            withTimeout(5_000L) { titlePatchEntered.await() }

            server.enqueue(MockResponse().setResponseCode(200).setBody("{}"))
            server.enqueue(
                MockResponse()
                    .addHeader(TASKS_OWNER_ROWS_HEADER, "1")
                    .addHeader(TASKS_REVISION_HEADER, "rev-3")
                    .setBody("""{"tasks":[{"id":"t-chk","title":"Remote rev 3","phase":"idle"}]}"""),
            )
            server.enqueue(MockResponse().addHeader(TASKS_OWNER_ROWS_HEADER, "1").setBody("""{"tasks":[]}"""))
            server.enqueue(MockResponse().setResponseCode(404).setBody("Not Found"))
            api.todoList()

            server.enqueue(
                MockResponse().setBody("""{"task":{"id":"t-chk","title":"Local title","phase":"idle"}}"""),
            )
            titlePatchRelease.complete(Unit)
            val titleOutcome = withTimeout(5_000L) { titlePatchJob.await() }
            assertFalse(titleOutcome.accepted)
        }
    }

    @Test
    fun equalRevisionDelayedDetailPreservesClearedActionAcrossSubsequent304() = runBlocking {
        MockWebServer().use { server ->
            val http = OkHttpClient.Builder().retryOnConnectionFailure(false).build()
            val detailEntered = CompletableDeferred<Unit>()
            val detailRelease = CompletableDeferred<Unit>()
            var blockDetailGet = false
            val api = HttpTasksApi({ path, method, body, options ->
                if (blockDetailGet && method == "GET" && path.contains("/tasks/t-act")) {
                    detailEntered.complete(Unit)
                    withTimeout(5_000L) { detailRelease.await() }
                }
                val rb = body?.toString()?.toRequestBody("application/json".toMediaType())
                val req = Request.Builder().url(server.url(path)).method(method, rb).apply {
                    options.headers.forEach { (k, v) -> header(k, v) }
                }.build()
                http.newCall(req).execute()
            }, MutableStateFlow(setOf("todo_images")))

            // 1. Seed R1 row.
            server.enqueue(
                MockResponse()
                    .addHeader(TASKS_OWNER_ROWS_HEADER, "1")
                    .addHeader(TASKS_REVISION_HEADER, "rev-1")
                    .setBody(
                        """
                        {
                          "tasks": [
                            {
                              "id": "t-act",
                              "title": "Action R1",
                              "phase": "idle",
                              "updated_at": "2026-12-28T01:00:00Z"
                            }
                          ]
                        }
                        """.trimIndent(),
                    ),
            )
            server.enqueue(MockResponse().addHeader(TASKS_OWNER_ROWS_HEADER, "1").setBody("""{"tasks":[]}"""))
            server.enqueue(MockResponse().setResponseCode(404).setBody("Not Found"))
            val seeded = api.todoList().todos.single()
            assertEquals("Action R1", seeded.title)

            // 2. Start detail GET (blocked mid-flight).
            blockDetailGet = true
            val detailJob = async(Dispatchers.IO) { api.todo("t-act") }
            withTimeout(5_000L) { detailEntered.await() }
            blockDetailGet = false

            // 3. Concurrent write at the SAME updatedAt advances knownTodos/todoCacheVersions while detail GET is in flight.
            server.enqueue(
                MockResponse().setBody(
                    """
                    {
                      "task": {
                        "id": "t-act",
                        "title": "Resolved R1",
                        "phase": "idle",
                        "updated_at": "2026-12-28T01:00:00Z"
                      }
                    }
                    """.trimIndent(),
                ),
            )
            val refreshed = api.patchTodo("t-act", title = "Resolved R1", notes = null, done = null)
            assertEquals("Resolved R1", refreshed.title)
            assertEquals(persona.core.contracts.generated.TodoPhase.Todo, refreshed.view?.phase)
            assertNull(refreshed.planId)
            assertNull(refreshed.ask)

            // 4. Release delayed same-revision detail GET carrying stale ask + plan_id + hydrated notes.
            server.enqueue(
                MockResponse().setBody(
                    """
                    {
                      "task": {
                        "id": "t-act",
                        "title": "Action R1",
                        "notes": "Hydrated R1 notes",
                        "phase": "needs_you",
                        "plan_id": "plan-1",
                        "ask": {"outcome":"decide","asked_at":"2026-12-28T01:00:00Z","question":"Ship?"},
                        "updated_at": "2026-12-28T01:00:00Z"
                      }
                    }
                    """.trimIndent(),
                ),
            )
            detailRelease.complete(Unit)
            val detail = withTimeout(5_000L) { detailJob.await() }!!
            assertEquals("Resolved R1", detail.title)
            assertEquals("Hydrated R1 notes", detail.notes)
            assertEquals(persona.core.contracts.generated.TodoPhase.Todo, detail.view?.phase)
            assertNull(detail.planId)
            assertNull(detail.ask)

            // 5. Subsequent revision-304 todoList() serves cachedTodoList: cleared plan/ask MUST NOT reappear!
            server.enqueue(MockResponse().setResponseCode(304).addHeader(TASKS_REVISION_HEADER, "rev-1"))
            server.enqueue(MockResponse().setResponseCode(404).setBody("Not Found"))
            val after304 = api.todoList().todos.single()
            assertEquals("Resolved R1", after304.title)
            assertEquals("Hydrated R1 notes", after304.notes)
            assertEquals(persona.core.contracts.generated.TodoPhase.Todo, after304.view?.phase)
            assertNull(after304.planId)
            assertNull(after304.ask)
            assertFalse(api.todoNeedsDetail(after304))
        }
    }

    @Test
    fun legacyFallbackRevalidatesBaselineBeforeTodosDispatchAndActionResolutionSurvives304() = runBlocking {
        MockWebServer().use { server ->
            val http = OkHttpClient.Builder().retryOnConnectionFailure(false).build()
            val corePatchEntered = CompletableDeferred<Unit>()
            val corePatchRelease = CompletableDeferred<Unit>()
            val actDetailEntered = CompletableDeferred<Unit>()
            val actDetailRelease = CompletableDeferred<Unit>()
            val bndDetailEntered = CompletableDeferred<Unit>()
            val bndDetailRelease = CompletableDeferred<Unit>()
            var blockCorePatch = false
            var blockActDetail = false
            var blockBndDetail = false
            val api = HttpTasksApi({ path, method, body, options ->
                if (blockCorePatch && method == "PATCH" && path.contains("/tasks/t-fb")) {
                    corePatchEntered.complete(Unit)
                    withTimeout(5_000L) { corePatchRelease.await() }
                }
                if (blockActDetail && method == "GET" && path.contains("/tasks/t-act2")) {
                    actDetailEntered.complete(Unit)
                    withTimeout(5_000L) { actDetailRelease.await() }
                }
                if (blockBndDetail && method == "GET" && path.contains("/tasks/t-bnd")) {
                    bndDetailEntered.complete(Unit)
                    withTimeout(5_000L) { bndDetailRelease.await() }
                }
                val rb = body?.toString()?.toRequestBody("application/json".toMediaType())
                val req = Request.Builder().url(server.url(path)).method(method, rb).apply {
                    options.headers.forEach { (k, v) -> header(k, v) }
                }.build()
                http.newCall(req).execute()
            }, MutableStateFlow(setOf("todo_images")))

            // Part A (P1): Hydrate R1 t-fb, start notes PATCH; while /tasks/t-fb awaits router 404, R2 arrives.
            // Fallback to /todos/t-fb MUST abort with TodoDetailStaleException BEFORE sending /todos PATCH!
            server.enqueue(
                MockResponse()
                    .addHeader(TASKS_OWNER_ROWS_HEADER, "1")
                    .addHeader(TASKS_REVISION_HEADER, "rev-1")
                    .setBody("""{"tasks":[{"id":"t-fb","title":"R1","phase":"idle","updated_at":"2026-12-28T01:00:00Z"}]}"""),
            )
            server.enqueue(MockResponse().addHeader(TASKS_OWNER_ROWS_HEADER, "1").setBody("""{"tasks":[]}"""))
            server.enqueue(MockResponse().setResponseCode(404).setBody("Not Found"))
            api.todoList()

            server.enqueue(
                MockResponse().setBody("""{"task":{"id":"t-fb","title":"R1","notes":"R1 notes","phase":"idle","updated_at":"2026-12-28T01:00:00Z"}}"""),
            )
            val hydratedR1 = api.todo("t-fb")!!
            assertFalse(api.todoNeedsDetail(hydratedR1))

            blockCorePatch = true
            val patchJob = async(Dispatchers.IO) {
                runCatching {
                    api.patchTodoChecked("t-fb", notes = "Stale R1 edit", requireHydratedBaseline = hydratedR1)
                }
            }
            withTimeout(5_000L) { corePatchEntered.await() }
            blockCorePatch = false

            // Refresh falls back to legacy /todos and caches newer R2 (switching domain TASK -> LEGACY)
            // before Core PATCH receives router 404: beforeLegacyRetry MUST still reject stale R1 baseline!
            server.enqueue(MockResponse().setResponseCode(200).setBody("{}")) // /tasks/revision
            server.enqueue(MockResponse().setResponseCode(404).setBody("Not Found")) // /tasks active -> UseLegacy
            server.enqueue(
                MockResponse().setBody(
                    """
                    {
                      "todos": [
                        {"id":"t-fb","title":"Legacy R2","notes":"Remote legacy R2 notes","updated_at":"2026-12-28T02:00:00Z"}
                      ]
                    }
                    """.trimIndent(),
                ),
            )
            val legacyR2 = api.todoList().todos.single()
            assertEquals("Legacy R2", legacyR2.title)
            assertEquals("2026-12-28T02:00:00Z", legacyR2.updatedAt)

            val countBefore404 = server.requestCount
            server.enqueue(MockResponse().setResponseCode(404).setBody("Not Found"))
            corePatchRelease.complete(Unit)
            val patchFailure = withTimeout(5_000L) { patchJob.await() }.exceptionOrNull()
            assertTrue(
                "Expected TodoDetailStaleException before /todos fallback, got $patchFailure",
                patchFailure is persona.core.contracts.api.TodoDetailStaleException && patchFailure.todoId == "t-fb",
            )
            // Exactly 1 request (the /tasks 404) — ZERO fallback PATCH dispatched to /todos/t-fb!
            assertEquals(countBefore404 + 1, server.requestCount)

            // Part B (P2 #4): Actual answerTaskWithOutcome + dismissPlan during equal-revision detail GET
            // MUST update HTTP caches so resolved ask/plan NEVER reappear on detail completion or subsequent 304!
            // Note: previous refresh switched cachedTodoList to legacy (revision=null), so no revision probe here.
            server.enqueue(
                MockResponse()
                    .addHeader(TASKS_OWNER_ROWS_HEADER, "1")
                    .addHeader(TASKS_REVISION_HEADER, "rev-3")
                    .setBody("""{"tasks":[{"id":"t-act2","title":"Act","phase":"idle","updated_at":"2026-12-28T01:00:00Z"}]}"""),
            )
            server.enqueue(MockResponse().addHeader(TASKS_OWNER_ROWS_HEADER, "1").setBody("""{"tasks":[]}"""))
            server.enqueue(MockResponse().setResponseCode(404).setBody("Not Found"))
            api.todoList()

            blockActDetail = true
            val actDetailJob = async(Dispatchers.IO) { api.todo("t-act2") }
            withTimeout(5_000L) { actDetailEntered.await() }
            blockActDetail = false

            // Answer ask and dismiss plan via actual TasksApi action routes while detail GET is in flight.
            server.enqueue(MockResponse().setBody("""{"delivered":"delivered"}"""))
            api.answerTaskWithOutcome("t-act2", "2026-12-28T01:00:00Z", persona.core.contracts.api.AskAnswer.Option("Yes"))
            server.enqueue(MockResponse().setBody("""{"plan":{"id":"plan-9","state":"dismissed","tasks":[{"todo_id":"t-act2"}]}}"""))
            api.dismissPlan("plan-9")

            // Release delayed equal-revision detail GET carrying stale ask + plan_id + hydrated notes.
            server.enqueue(
                MockResponse().setBody(
                    """
                    {
                      "task": {
                        "id": "t-act2",
                        "title": "Act",
                        "notes": "Hydrated action notes",
                        "phase": "needs_you",
                        "plan_id": "plan-9",
                        "ask": {"outcome":"decide","asked_at":"2026-12-28T01:00:00Z","question":"Ship?"},
                        "updated_at": "2026-12-28T01:00:00Z"
                      }
                    }
                    """.trimIndent(),
                ),
            )
            actDetailRelease.complete(Unit)
            val actDetail = withTimeout(5_000L) { actDetailJob.await() }!!
            assertEquals("Hydrated action notes", actDetail.notes)
            assertNull(actDetail.ask)
            assertNull(actDetail.planId)

            // Subsequent revision-304 todoList() serves cachedTodoList: resolved ask/plan stay null!
            server.enqueue(MockResponse().setResponseCode(304).addHeader(TASKS_REVISION_HEADER, "rev-3"))
            server.enqueue(MockResponse().setResponseCode(404).setBody("Not Found"))
            val actAfter304 = api.todoList().todos.single()
            assertEquals("Hydrated action notes", actAfter304.notes)
            assertNull(actAfter304.ask)
            assertNull(actAfter304.planId)

            // Part C (P2 #5): Bounded enrichment fallback MUST preserve concurrent equal-revision notes PATCH!
            // First seed t-bnd in Core TASK domain (phase=idle -> no bounded enrichment yet).
            server.enqueue(MockResponse().setResponseCode(200).setBody("{}"))
            server.enqueue(
                MockResponse()
                    .addHeader(TASKS_OWNER_ROWS_HEADER, "1")
                    .addHeader(TASKS_REVISION_HEADER, "rev-4a")
                    .setBody("""{"tasks":[{"id":"t-bnd","title":"Before","phase":"idle","updated_at":"2026-12-28T01:00:00Z"}]}"""),
            )
            server.enqueue(MockResponse().addHeader(TASKS_OWNER_ROWS_HEADER, "1").setBody("""{"tasks":[]}"""))
            server.enqueue(MockResponse().setResponseCode(404).setBody("Not Found"))
            api.todoList()

            // Next refresh sees ask_pending=true at the SAME R1 revision, triggering bounded detail enrichment.
            server.enqueue(MockResponse().setResponseCode(200).setBody("{}"))
            server.enqueue(
                MockResponse()
                    .addHeader(TASKS_OWNER_ROWS_HEADER, "1")
                    .addHeader(TASKS_REVISION_HEADER, "rev-4")
                    .setBody("""{"tasks":[{"id":"t-bnd","title":"Before","phase":"needs_you","ask_pending":true,"updated_at":"2026-12-28T01:00:00Z"}]}"""),
            )
            server.enqueue(MockResponse().addHeader(TASKS_OWNER_ROWS_HEADER, "1").setBody("""{"tasks":[]}"""))
            server.enqueue(MockResponse().setResponseCode(404).setBody("Not Found"))
            blockBndDetail = true
            val listJob = async(Dispatchers.IO) { api.todoList() }
            withTimeout(5_000L) { bndDetailEntered.await() }
            blockBndDetail = false

            // Concurrent same-revision notes PATCH hydrates t-bnd with fresher title & notes while enrichment is blocked!
            server.enqueue(
                MockResponse().setBody("""{"task":{"id":"t-bnd","title":"Patched Title","notes":"Patched R1 notes","phase":"idle","updated_at":"2026-12-28T01:00:00Z"}}"""),
            )
            val patchedBnd = api.patchTodo("t-bnd", title = "Patched Title", notes = "Patched R1 notes", done = null)
            assertFalse(api.todoNeedsDetail(patchedBnd))

            // Release delayed bounded enrichment returning stale same-revision detail -> commitDetailIfFresh rejects it
            // and mergeCoreRows MUST keep currentKnown (Patched Title + Patched R1 notes) instead of narrow `next`!
            server.enqueue(
                MockResponse().setBody("""{"task":{"id":"t-bnd","title":"Before","notes":"Stale detail","phase":"needs_you","updated_at":"2026-12-28T01:00:00Z"}}"""),
            )
            bndDetailRelease.complete(Unit)
            val bndResult = withTimeout(5_000L) { listJob.await() }.todos.single()
            assertEquals("Patched Title", bndResult.title)
            assertEquals("Patched R1 notes", bndResult.notes)
            assertFalse(api.todoNeedsDetail(bndResult))
        }
    }

    @Test
    fun snapshotCacheVersionsRemainImmutableAndOlderAskOrLegacyDetailCannotClobber() = runBlocking {
        MockWebServer().use { server ->
            val http = OkHttpClient.Builder().retryOnConnectionFailure(false).build()
            val askAnswerEntered = CompletableDeferred<Unit>()
            val askAnswerRelease = CompletableDeferred<Unit>()
            val legacyDetailEntered = CompletableDeferred<Unit>()
            val legacyDetailRelease = CompletableDeferred<Unit>()
            var blockAskAnswer = false
            var blockLegacyDetail = false
            val api = HttpTasksApi({ path, method, body, options ->
                if (blockAskAnswer && method == "POST" && path.contains("/asks/ask-a/answer")) {
                    askAnswerEntered.complete(Unit)
                    withTimeout(5_000L) { askAnswerRelease.await() }
                }
                if (blockLegacyDetail && method == "GET" && path.contains("/todos/t-leg-act")) {
                    legacyDetailEntered.complete(Unit)
                    withTimeout(5_000L) { legacyDetailRelease.await() }
                }
                val rb = body?.toString()?.toRequestBody("application/json".toMediaType())
                val req = Request.Builder().url(server.url(path)).method(method, rb).apply {
                    options.headers.forEach { (k, v) -> header(k, v) }
                }.build()
                http.newCall(req).execute()
            }, MutableStateFlow(setOf("todo_images", "todo_revision")))

            // 1. Immutable snapshot cacheVersionsByTodoId across Core 304 + hydration + PATCH.
            server.enqueue(
                MockResponse()
                    .addHeader(TASKS_OWNER_ROWS_HEADER, "1")
                    .addHeader(TASKS_REVISION_HEADER, "rev-1")
                    .setBody("""{"tasks":[{"id":"t-v","title":"Narrow","phase":"idle"}]}"""),
            )
            server.enqueue(MockResponse().addHeader(TASKS_OWNER_ROWS_HEADER, "1").setBody("""{"tasks":[]}"""))
            server.enqueue(MockResponse().setResponseCode(404).setBody("Not Found"))
            val snapV1 = api.todoList()
            val v1 = snapV1.cacheVersionsByTodoId["t-v"]!!
            assertTrue(v1 > 0L)

            // 304 snapshot carries immutable v1 even after detail hydrates to v2 and PATCH commits v3.
            server.enqueue(MockResponse().setResponseCode(304).addHeader(TASKS_REVISION_HEADER, "rev-1"))
            server.enqueue(MockResponse().setResponseCode(404).setBody("Not Found"))
            val snap304 = api.todoList()
            assertEquals(v1, snap304.cacheVersionsByTodoId["t-v"])

            server.enqueue(MockResponse().setBody("""{"task":{"id":"t-v","title":"Narrow","notes":"Hydrated","phase":"idle"}}"""))
            api.todo("t-v")
            server.enqueue(MockResponse().setBody("""{"task":{"id":"t-v","title":"Narrow","notes":"Edited","phase":"idle"}}"""))
            val patchOutcome = api.patchTodoChecked("t-v", notes = "Edited")
            assertTrue(patchOutcome.committedCacheVersion > v1)
            assertEquals(v1, snap304.cacheVersionsByTodoId["t-v"])

            // 2. Legacy list + answerTaskWithOutcome + delayed legacy detail GET + legacy 304 preserves ask == null,
            // and answering older ask A while ask B arrives preserves ask B!
            server.enqueue(MockResponse().setResponseCode(200).setBody("{}")) // /tasks/revision
            server.enqueue(MockResponse().setResponseCode(404).setBody("Not Found")) // /tasks active -> legacy
            server.enqueue(
                MockResponse()
                    .addHeader("X-Persona-Todos-Revision", "leg-rev-1")
                    .setBody(
                        """
                        {
                          "todos": [
                            {
                              "id": "t-leg-act",
                              "title": "Legacy Task",
                              "notes": "Legacy notes",
                              "updated_at": "2026-12-28T01:00:00Z",
                              "ask": {"outcome":"decide","asked_at":"2026-12-28T01:00:00Z","question":"Ask A?"}
                            }
                          ]
                        }
                        """.trimIndent(),
                    ),
            )
            val legInitial = api.todoList().todos.single()
            assertEquals("Ask A?", legInitial.ask?.question)

            // Start answering ask-a (blocked while ask B arrives via list refresh!).
            blockAskAnswer = true
            val answerAJob = async(Dispatchers.IO) {
                api.answerAsk(
                    todoId = "t-leg-act",
                    askId = "ask-a",
                    answer = persona.core.contracts.generated.TodoAskAnswer(option = "Yes"),
                )
            }
            withTimeout(5_000L) { askAnswerEntered.await() }
            blockAskAnswer = false

            // Ask B enters the cache at R2 while answerAsk(ask-a) is pending.
            server.enqueue(MockResponse().setResponseCode(200).setBody("{}")) // /todos/revision
            server.enqueue(MockResponse().setResponseCode(404).setBody("Not Found")) // /tasks -> legacy
            server.enqueue(
                MockResponse()
                    .addHeader("X-Persona-Todos-Revision", "leg-rev-2")
                    .setBody(
                        """
                        {
                          "todos": [
                            {
                              "id": "t-leg-act",
                              "title": "Legacy Task",
                              "notes": "Legacy notes",
                              "updated_at": "2026-12-28T02:00:00Z",
                              "ask": {"outcome":"decide","asked_at":"2026-12-28T02:00:00Z","question":"Ask B?"}
                            }
                          ]
                        }
                        """.trimIndent(),
                    ),
            )
            val withAskB = api.todoList().todos.single()
            assertEquals("Ask B?", withAskB.ask?.question)

            // Complete answerAsk(ask-a): MUST NOT erase newer Ask B from knownTodos or cachedTodoList!
            server.enqueue(MockResponse().setBody("""{"ask":"ask-a","outcome":"decide","delivered":"delivered"}"""))
            askAnswerRelease.complete(Unit)
            withTimeout(5_000L) { answerAJob.await() }

            server.enqueue(MockResponse().setResponseCode(304).addHeader("X-Persona-Todos-Revision", "leg-rev-2"))
            val afterAnswerA304 = api.todoList().todos.single()
            assertEquals("Ask B?", afterAnswerA304.ask?.question)

            // Now resolve Ask B via answerTaskWithOutcome while a delayed legacy detail GET is in flight.
            blockLegacyDetail = true
            val legDetailJob = async(Dispatchers.IO) { api.todo("t-leg-act") }
            withTimeout(5_000L) { legacyDetailEntered.await() }
            blockLegacyDetail = false

            server.enqueue(MockResponse().setBody("""{"delivered":"delivered"}"""))
            api.answerTaskWithOutcome("t-leg-act", "2026-12-28T02:00:00Z", persona.core.contracts.api.AskAnswer.Option("Yes"))

            // Delayed equal-revision legacy detail GET carrying stale Ask B MUST be rejected (returns null),
            // and subsequent legacy 304 MUST keep ask == null!
            server.enqueue(
                MockResponse().setBody(
                    """
                    {
                      "todo": {
                        "id": "t-leg-act",
                        "title": "Legacy Task",
                        "notes": "Legacy notes",
                        "updated_at": "2026-12-28T02:00:00Z",
                        "ask": {"outcome":"decide","asked_at":"2026-12-28T02:00:00Z","question":"Ask B?"}
                      }
                    }
                    """.trimIndent(),
                ),
            )
            legacyDetailRelease.complete(Unit)
            assertNull(withTimeout(5_000L) { legDetailJob.await() })

            server.enqueue(MockResponse().setResponseCode(304).addHeader("X-Persona-Todos-Revision", "leg-rev-2"))
            val finalLegacy304 = api.todoList().todos.single()
            assertNull(finalLegacy304.ask)
        }
    }
}
