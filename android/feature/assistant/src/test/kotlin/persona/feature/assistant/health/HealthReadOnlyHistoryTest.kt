package persona.feature.assistant.health

import java.io.ByteArrayOutputStream
import java.io.OutputStream
import java.nio.charset.StandardCharsets
import java.util.Collections
import kotlin.random.Random
import kotlinx.coroutines.CompletableDeferred
import kotlinx.coroutines.async
import kotlinx.coroutines.test.runTest
import okhttp3.mockwebserver.MockResponse
import okhttp3.mockwebserver.MockWebServer
import org.junit.After
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertNotEquals
import org.junit.Assert.assertNotNull
import org.junit.Assert.assertNull
import org.junit.Assert.assertTrue
import org.junit.Before
import org.junit.Test
import persona.core.contracts.api.AssistantManagerChoice
import persona.core.hub.HubError
import persona.core.hub.HubFailure
import persona.core.hub.HubHttpClient
import persona.core.hub.ManagerHeader

/**
 * Contract, HTTP transport, Manager isolation, and deterministic bounded-seed model tests for permanent
 * host-owned Health read-only history & export (#41744, REVIEW.md §1).
 */
class HealthReadOnlyHistoryTest {
    @Before fun setup() = AssistantManagerChoice.reset()
    @After fun cleanup() = AssistantManagerChoice.reset()

    @Test fun buildsCanonicalPathsForAllSixPermanentRoutes() {
        assertEquals(
            "/api/v1/assistant/health/history/intake?space=health&after=42&limit=50",
            HealthHistoryContract.historyPath(
                HealthHistoryDataset.Intake,
                HealthHistoryQuery(after = "42", limit = 50, types = listOf("heart_rate")),
            ),
        )
        assertEquals(
            "/api/v1/assistant/health/history/intake/export?space=health&limit=1000",
            HealthHistoryContract.exportPath(
                HealthHistoryDataset.Intake,
                HealthHistoryQuery(after = "0", limit = 5000),
            ),
        )
        assertEquals(
            "/api/v1/assistant/health/history/strength?space=health&limit=1",
            HealthHistoryContract.historyPath(
                HealthHistoryDataset.Strength,
                HealthHistoryQuery(after = "not-a-number", limit = 0),
            ),
        )
        assertEquals(
            "/api/v1/assistant/health/history/strength/export?space=health",
            HealthHistoryContract.exportPath(HealthHistoryDataset.Strength),
        )
        assertEquals(
            "/api/v1/assistant/health/history/samples?space=health&after=9&limit=25&types=heart_rate%2Cstep_count",
            HealthHistoryContract.historyPath(
                HealthHistoryDataset.Samples,
                HealthHistoryQuery(after = "9", limit = 25, types = listOf(" heart_rate ", "", "step_count")),
            ),
        )
        assertEquals(
            "/api/v1/assistant/health/history/samples/export?space=health&types=weight",
            HealthHistoryContract.exportPath(
                HealthHistoryDataset.Samples,
                HealthHistoryQuery(types = listOf("weight")),
            ),
        )
    }

    @Test fun sanitizesContentDispositionFilenamesSafely() {
        assertEquals(
            "health-intake-history.ndjson",
            HealthHistoryContract.parseExportFilename(null, HealthHistoryDataset.Intake),
        )
        assertEquals(
            "health-strength-2026.ndjson",
            HealthHistoryContract.parseExportFilename(
                """attachment; filename="health-strength-2026.ndjson"""",
                HealthHistoryDataset.Strength,
            ),
        )
        assertEquals(
            "health-samples-history.ndjson",
            HealthHistoryContract.parseExportFilename(
                """attachment; filename="../../etc/passwd"""",
                HealthHistoryDataset.Samples,
            ),
        )
        assertEquals(
            "health-intake-history.ndjson",
            HealthHistoryContract.parseExportFilename(
                "attachment; filename=bad/path.ndjson",
                HealthHistoryDataset.Intake,
            ),
        )
    }

    @Test fun parsesAllDatasetPagesAndDeduplicatesIncrementalRows() {
        val intake = HealthHistoryContract.parsePage(
            HealthHistoryDataset.Intake,
            """{"changes":[{"id":"i1","kind":"water","amount":250,"at":"2026-12-25T08:00:00Z","note":"Morning","seq":10,"created_at":"2026-12-25T08:00:01Z"}],"next":"10","has_more":true}""",
        )
        assertEquals(1, intake.changes.size)
        val firstIntake = intake.changes.single() as HealthIntakeHistoryRow
        assertEquals("i1", firstIntake.id)
        assertEquals(250.0, firstIntake.amount, 0.001)
        assertEquals("10", intake.next)
        assertTrue(intake.hasMore)

        val strength = HealthHistoryContract.parsePage(
            HealthHistoryDataset.Strength,
            """{"changes":[{"id":"s1","exercise":"squat","exercise_name":"Back Squat","weight":100,"reps":5,"warmup":false,"at":"2026-12-25T09:00:00Z","seq":20,"created_at":"2026-12-25T09:00:01Z"}],"next":"20","has_more":false}""",
        )
        val firstStrength = strength.changes.single() as HealthStrengthHistoryRow
        assertEquals("Back Squat", firstStrength.exerciseName)
        assertEquals(5, firstStrength.reps)
        assertFalse(strength.hasMore)

        val samples = HealthHistoryContract.parsePage(
            HealthHistoryDataset.Samples,
            """{"changes":[{"seq":30,"op":"upsert","uuid":"u-1","revision":2,"type":"heart_rate","value":62.5,"unit":"bpm","source_bundle_id":"com.example","source_name":"Watch","source_version":"1.0","generation":1,"associations":[{"uuid":"a-1","type":"workout"}]}],"next":"30","has_more":false,"high_water":"30"}""",
        )
        val firstSample = samples.changes.single() as HealthArchiveSampleHistoryRow
        assertEquals("heart_rate", firstSample.type)
        assertEquals("30", samples.highWater)
        assertEquals(1, firstSample.associations.size)

        val merged = HealthHistoryContract.appendUniqueRows(
            previous = listOf(firstIntake),
            incoming = listOf(firstIntake, firstIntake.copy(id = "i2", seq = 11)),
        )
        assertEquals(listOf("10:i1", "11:i2"), merged.map { it.stableKey })
    }

    @Test fun httpClientPreservesDefaultManagerIsolationEvenWhenSecondaryAssistantIsSelected() = runTest {
        // Select a secondary assistant in the sidebar; default Health history must NOT leak `X-Persona-Manager: work`.
        AssistantManagerChoice.choose("hub-1", "work", "work")

        val server = MockWebServer()
        server.start()
        val hubClient = HubHttpClient(hubId = "hub-1", fingerprint = null, version = "1.0")
        try {
            val api = HttpHealthReadOnlyHistoryApi(
                client = hubClient.client,
                baseUrl = server.url("/"),
                token = { "tok-test" },
                pinDefaultManagerQuery = true,
            )

            // 1. Default manager read (intake) while sidebar is on "work" -> no X-Persona-Manager header, no manager query.
            server.enqueue(
                MockResponse()
                    .setResponseCode(200)
                    .setBody("""{"changes":[{"id":"i1","kind":"water","amount":300,"at":"2026-12-25T10:00:00Z","note":"","seq":1,"created_at":"2026-12-25T10:00:00Z"}],"next":"1","has_more":false}"""),
            )
            val page = api.readPage(HealthHistoryDataset.Intake, HealthHistoryQuery(limit = 50))
            assertEquals(1, page.changes.size)
            val req1 = server.takeRequest()
            assertEquals("/api/v1/assistant/health/history/intake?space=health&limit=50", req1.path)
            assertEquals("Bearer tok-test", req1.getHeader("Authorization"))
            assertNull("default-manager health history must not inherit secondary sidebar manager", req1.getHeader(ManagerHeader))

            // 2. Explicit defaultManager matching manager collapses to default manager too.
            server.enqueue(
                MockResponse()
                    .setResponseCode(200)
                    .setHeader("Content-Disposition", """attachment; filename="health-samples-history.ndjson"""")
                    .setBody("{\"seq\":1,\"uuid\":\"u1\"}\n{\"seq\":2,\"uuid\":\"u2\"}\n"),
            )
            val sink = ByteArrayOutputStream()
            val export = api.exportNdjson(
                HealthHistoryDataset.Samples,
                HealthHistoryQuery(manager = "assistant", defaultManager = "assistant", types = listOf("heart_rate")),
                destination = sink,
            )
            assertEquals("health-samples-history.ndjson", export.filename)
            assertEquals(2, export.recordCount)
            assertEquals(sink.size().toLong(), export.bytes)
            assertEquals("{\"seq\":1,\"uuid\":\"u1\"}\n{\"seq\":2,\"uuid\":\"u2\"}\n", sink.toString(StandardCharsets.UTF_8.name()))
            val req2 = server.takeRequest()
            assertEquals("/api/v1/assistant/health/history/samples/export?space=health&types=heart_rate", req2.path)
            assertNull(req2.getHeader(ManagerHeader))

            // 3. Explicit non-default manager sends exact X-Persona-Manager header for strict isolation.
            server.enqueue(
                MockResponse()
                    .setResponseCode(200)
                    .setBody("""{"changes":[],"next":"5","has_more":false}"""),
            )
            api.readPage(
                HealthHistoryDataset.Strength,
                HealthHistoryQuery(after = "5", manager = "work", defaultManager = "assistant"),
            )
            val req3 = server.takeRequest()
            assertEquals("/api/v1/assistant/health/history/strength?space=health&after=5", req3.path)
            assertEquals("work", req3.getHeader(ManagerHeader))
        } finally {
            hubClient.close()
            server.shutdown()
        }
    }

    @Test fun streamingExportRunsOnIoThreadAndCountsMultiChunkUtf8WithoutFullBuffering() = runTest {
        val callerThread = Thread.currentThread().name
        val server = MockWebServer()
        server.start()
        val hubClient = HubHttpClient(hubId = "hub-stream", fingerprint = null, version = "1.0")
        try {
            val api = HttpHealthReadOnlyHistoryApi(
                client = hubClient.client,
                baseUrl = server.url("/"),
                token = { "tok-stream" },
                pinDefaultManagerQuery = true,
            )
            val lines = (1..260).map { seq ->
                """{"seq":$seq,"uuid":"u-$seq","note":"喝水记录-${"x".repeat(80)}"}"""
            }
            // Include blank lines and an EOF line without a trailing newline to test streaming boundary counting.
            val payload = lines.dropLast(1).joinToString("\n") + "\n\n   \n" + lines.last()
            val expectedBytes = payload.toByteArray(StandardCharsets.UTF_8)
            assertTrue("payload should span multiple 8 KiB chunks", expectedBytes.size > 24_000)

            server.enqueue(
                MockResponse()
                    .setResponseCode(200)
                    .setHeader("Content-Disposition", """attachment; filename="health-samples-history.ndjson"""")
                    .setChunkedBody(payload, 4096),
            )

            val writeThreads = Collections.synchronizedSet(mutableSetOf<String>())
            val chunkSizes = Collections.synchronizedList(mutableListOf<Int>())
            val captured = ByteArrayOutputStream()
            val recordingSink = object : OutputStream() {
                override fun write(b: Int) {
                    writeThreads += Thread.currentThread().name
                    chunkSizes += 1
                    captured.write(b)
                }

                override fun write(b: ByteArray, off: Int, len: Int) {
                    writeThreads += Thread.currentThread().name
                    chunkSizes += len
                    captured.write(b, off, len)
                }
            }

            val controller = HealthReadOnlyHistoryController(api)
            controller.bindScope("hub-stream", manager = null, defaultManager = "assistant")
            controller.selectDataset(HealthHistoryDataset.Samples)
            val result = controller.exportCurrent { writeTo -> writeTo(recordingSink) }

            assertNotNull(result)
            assertEquals("health-samples-history.ndjson", result!!.filename)
            assertEquals(260, result.recordCount)
            assertEquals(expectedBytes.size.toLong(), result.bytes)
            assertEquals(payload, captured.toString(StandardCharsets.UTF_8.name()))
            assertTrue("export must stream across multiple bounded chunks", chunkSizes.size > 1)
            assertTrue("each chunk must stay bounded to 8 KiB", chunkSizes.all { it <= 8192 })
            assertTrue("export writes must run off the caller thread", writeThreads.isNotEmpty())
            assertTrue("no export write may run on caller thread $callerThread", writeThreads.none { it == callerThread })
            assertEquals(result, controller.state.value.lastExport)
        } finally {
            hubClient.close()
            server.shutdown()
        }
    }

    @Test fun olderManager404MarksHistoryUnsupportedClearsErrorsAndSuppressesRepeatRequests() = runTest {
        val server = MockWebServer()
        server.start()
        val hubClient = HubHttpClient(hubId = "hub-legacy", fingerprint = null, version = "1.0")
        try {
            val api = HttpHealthReadOnlyHistoryApi(
                client = hubClient.client,
                baseUrl = server.url("/"),
                token = { "tok-legacy" },
                pinDefaultManagerQuery = true,
            )
            val sharedUnsupportedScopes = mutableSetOf<String>()
            val controller = HealthReadOnlyHistoryController(api, unsupportedScopes = sharedUnsupportedScopes)
            controller.bindScope("hub-legacy", manager = null, defaultManager = "assistant")

            // 1. Older Manager returns 404 -> marks unsupported without surfacing an error banner.
            server.enqueue(MockResponse().setResponseCode(404).setBody("404 page not found"))
            controller.loadInitial()
            val after404 = controller.state.value
            assertTrue(after404.unsupported)
            assertNull(after404.error)
            assertNull(after404.exportError)
            assertFalse(after404.loading)
            assertEquals(1, server.requestCount)

            // 2. Subsequent loads, dataset switches, and exports on the same scope are suppressed (zero extra HTTP calls).
            assertFalse(controller.selectDataset(HealthHistoryDataset.Strength))
            controller.loadInitial()
            controller.loadMore()
            val exportResult = controller.exportCurrent { writeTo -> writeTo(ByteArrayOutputStream()) }
            assertNull(exportResult)
            assertEquals(1, server.requestCount)

            // 3. Re-creating the controller for the same unsupported scope reuses the cache without re-probing.
            val remounted = HealthReadOnlyHistoryController(api, unsupportedScopes = sharedUnsupportedScopes)
            remounted.bindScope("hub-legacy", manager = null, defaultManager = "assistant")
            remounted.loadInitial()
            assertTrue(remounted.state.value.unsupported)
            assertEquals(1, server.requestCount)

            // 4. Switching to a newer hub/manager clears unsupported and loads normally (200 OK).
            server.enqueue(
                MockResponse()
                    .setResponseCode(200)
                    .setBody("""{"changes":[{"id":"i1","kind":"water","amount":200,"at":"2026-12-25T08:00:00Z","note":"","seq":1,"created_at":"2026-12-25T08:00:00Z"}],"next":"1","has_more":false}"""),
            )
            remounted.bindScope("hub-modern", manager = null, defaultManager = "assistant")
            assertFalse(remounted.state.value.unsupported)
            remounted.loadInitial()
            assertFalse(remounted.state.value.unsupported)
            assertEquals(1, remounted.state.value.rows.size)
            assertEquals(2, server.requestCount)

            // 5. Supporting Manager returning 503 (store unavailable) stays a retryable error, NOT unsupported.
            server.enqueue(MockResponse().setResponseCode(503).setBody("""{"error":"store unavailable"}"""))
            remounted.bindScope("hub-503", manager = null, defaultManager = "assistant")
            remounted.loadInitial()
            assertFalse(remounted.state.value.unsupported)
            assertNotNull(remounted.state.value.error)
            assertNotEquals(0, remounted.state.value.error!!.length)
        } finally {
            hubClient.close()
            server.shutdown()
        }
    }

    @Test fun defaultManagerSwitchUsesDistinctUnsupportedCacheKeyInsteadOfReusingOld404() = runTest {
        // Production HealthSpaceBody always passes manager = null, so routing targets the current
        // default Manager. The unsupported cache key must therefore identify that concrete default
        // Manager; otherwise switching to a history-capable default reuses the old Manager's 404.
        val readDefaultManagers = mutableListOf<String?>()
        val api = object : HealthReadOnlyHistoryApi {
            override suspend fun readPage(
                dataset: HealthHistoryDataset,
                query: HealthHistoryQuery,
            ): HealthHistoryPage<HealthHistoryRow> {
                readDefaultManagers += query.defaultManager
                if (query.defaultManager == "old-manager") {
                    throw HubFailure(HubError.Server, "HTTP 404", status = 404)
                }
                return HealthHistoryPage(
                    changes = listOf(
                        HealthIntakeHistoryRow(
                            "i-new", "water", 200.0, "2026-12-25T08:00:00Z", "", 1L,
                            "2026-12-25T08:00:00Z",
                        ),
                    ),
                    next = "1",
                    hasMore = false,
                )
            }

            override suspend fun exportNdjson(
                dataset: HealthHistoryDataset,
                query: HealthHistoryQuery,
                destination: OutputStream,
            ): HealthHistoryExportResult = error("export not exercised by this test")
        }

        val sharedUnsupportedScopes = mutableSetOf<String>()
        val controller = HealthReadOnlyHistoryController(api, unsupportedScopes = sharedUnsupportedScopes)

        // 1. The old default Manager lacks the routes -> its 404 is cached for its own scope.
        controller.bindScope("hub-1", manager = null, defaultManager = "old-manager")
        controller.loadInitial()
        assertTrue(controller.state.value.unsupported)

        // 2. Switching the default Manager to a supporting one must re-probe, not inherit the 404.
        controller.bindScope("hub-1", manager = null, defaultManager = "new-manager")
        assertFalse(
            "new default Manager must not reuse the old default Manager's unsupported cache",
            controller.state.value.unsupported,
        )
        controller.loadInitial()
        assertFalse(controller.state.value.unsupported)
        assertEquals(1, controller.state.value.rows.size)

        // 3. Switching back to the old Manager reuses its cached 404 without another probe.
        controller.bindScope("hub-1", manager = null, defaultManager = "old-manager")
        assertTrue(controller.state.value.unsupported)
        controller.loadInitial()
        assertEquals(listOf("old-manager", "new-manager"), readDefaultManagers)

        // 4. A remounted controller sharing the cache also keys the two default Managers separately.
        val remounted = HealthReadOnlyHistoryController(api, unsupportedScopes = sharedUnsupportedScopes)
        remounted.bindScope("hub-1", manager = null, defaultManager = "new-manager")
        assertFalse(remounted.state.value.unsupported)
        remounted.bindScope("hub-1", manager = null, defaultManager = "old-manager")
        assertTrue(remounted.state.value.unsupported)
    }

    /**
     * Deterministic bounded-seed model test (REVIEW.md §1 New-FSM anti-rot):
     * Interleaves scope/manager switches, dataset switches, paginated reads, streaming exports,
     * 404 unsupported transitions, and out-of-order completions.
     */
    @Test fun controllerModelInvariantsHoldUnderSeededInterleavedOperations() = runTest {
        val seeds = listOf(101L, 202L, 303L, 404L)
        val scopes = listOf("hub-a" to null, "hub-a" to "work", "hub-b" to null, "hub-legacy" to null)
        val datasets = HealthHistoryDataset.entries

        for (seed in seeds) {
            val rng = Random(seed)
            data class PendingRead(
                val dataset: HealthHistoryDataset,
                val manager: String?,
                val after: Long,
                val gate: CompletableDeferred<HealthHistoryPage<HealthHistoryRow>>,
            )
            data class PendingExport(
                val dataset: HealthHistoryDataset,
                val manager: String?,
                val destination: OutputStream,
                val gate: CompletableDeferred<HealthHistoryExportResult>,
            )

            val pendingReads = mutableListOf<PendingRead>()
            val pendingExports = mutableListOf<PendingExport>()
            val api = object : HealthReadOnlyHistoryApi {
                override suspend fun readPage(
                    dataset: HealthHistoryDataset,
                    query: HealthHistoryQuery,
                ): HealthHistoryPage<HealthHistoryRow> {
                    val gate = CompletableDeferred<HealthHistoryPage<HealthHistoryRow>>()
                    pendingReads += PendingRead(dataset, query.manager, query.after?.toLongOrNull() ?: 0L, gate)
                    return gate.await()
                }

                override suspend fun exportNdjson(
                    dataset: HealthHistoryDataset,
                    query: HealthHistoryQuery,
                    destination: OutputStream,
                ): HealthHistoryExportResult {
                    val gate = CompletableDeferred<HealthHistoryExportResult>()
                    pendingExports += PendingExport(dataset, query.manager, destination, gate)
                    return gate.await()
                }
            }

            val controller = HealthReadOnlyHistoryController(api, pageLimit = 2)
            controller.bindScope("hub-a", manager = null, defaultManager = "assistant")
            val jobs = mutableListOf<kotlinx.coroutines.Job>()

            fun rowFor(dataset: HealthHistoryDataset, manager: String?, seq: Long): HealthHistoryRow {
                val tag = "${manager ?: "default"}:${dataset.slug}:$seq"
                return when (dataset) {
                    HealthHistoryDataset.Intake -> HealthIntakeHistoryRow(
                        id = tag, kind = "water", amount = seq.toDouble(), at = "2026-12-25T00:00:00Z",
                        note = tag, seq = seq, createdAt = "2026-12-25T00:00:00Z",
                    )
                    HealthHistoryDataset.Strength -> HealthStrengthHistoryRow(
                        id = tag, exercise = "squat", exerciseName = tag, weight = 60.0, reps = 5,
                        warmup = false, at = "2026-12-25T00:00:00Z", seq = seq, createdAt = "2026-12-25T00:00:00Z",
                    )
                    HealthHistoryDataset.Samples -> HealthArchiveSampleHistoryRow(
                        seq = seq, op = "upsert", uuid = tag, revision = 1, type = "heart_rate",
                        value = 60.0, unit = "bpm", sourceName = tag,
                    )
                }
            }

            fun verifyInvariants(expectedManager: String?) {
                val st = controller.state.value
                // 1. Unique stable keys.
                assertEquals(st.rows.size, st.rows.map { it.stableKey }.toSet().size)
                // 2. Every row belongs strictly to the active (manager, dataset).
                val expectedPrefix = "${expectedManager ?: "default"}:${st.dataset.slug}:"
                for (row in st.rows) {
                    val id = when (row) {
                        is HealthIntakeHistoryRow -> row.id
                        is HealthStrengthHistoryRow -> row.id
                        is HealthArchiveSampleHistoryRow -> row.uuid
                    }
                    assertTrue(
                        "seed=$seed leaked row=$id into scope=${st.scopeKey} dataset=${st.dataset}",
                        id.startsWith(expectedPrefix),
                    )
                }
                // 3. Export metadata, if present, matches active dataset & manager tag encoded in filename.
                st.lastExport?.let { exp ->
                    assertEquals(st.dataset, exp.dataset)
                    assertTrue(exp.filename.contains("${expectedManager ?: "default"}-${st.dataset.slug}"))
                    assertTrue(exp.bytes >= 0L)
                }
                // 4. Unsupported state keeps errors cleared and suppresses active work.
                if (st.unsupported) {
                    assertNull(st.error)
                    assertNull(st.exportError)
                    assertFalse(st.loading)
                    assertFalse(st.loadingMore)
                    assertFalse(st.exporting)
                    assertTrue(st.rows.isEmpty())
                }
            }

            var currentManager: String? = null
            repeat(70) {
                when (rng.nextInt(7)) {
                    0 -> {
                        val (hub, mgr) = scopes[rng.nextInt(scopes.size)]
                        currentManager = mgr
                        controller.bindScope(hub, manager = mgr, defaultManager = "assistant")
                    }
                    1 -> {
                        controller.selectDataset(datasets[rng.nextInt(datasets.size)])
                    }
                    2 -> {
                        jobs += async { controller.loadInitial() }
                    }
                    3 -> {
                        jobs += async { controller.loadMore() }
                    }
                    4 -> {
                        jobs += async { controller.exportCurrent { writeTo -> writeTo(ByteArrayOutputStream()) } }
                    }
                    5 -> {
                        if (pendingReads.isNotEmpty()) {
                            val pick = pendingReads.removeAt(rng.nextInt(pendingReads.size))
                            val rows = listOf(
                                rowFor(pick.dataset, pick.manager, pick.after + 1),
                                rowFor(pick.dataset, pick.manager, pick.after + 2),
                            )
                            pick.gate.complete(
                                HealthHistoryPage(
                                    changes = rows,
                                    next = (pick.after + 2).toString(),
                                    hasMore = pick.after < 4,
                                ),
                            )
                        } else if (pendingExports.isNotEmpty()) {
                            val pick = pendingExports.removeAt(rng.nextInt(pendingExports.size))
                            val prefix = "${pick.manager ?: "default"}:${pick.dataset.slug}:1"
                            val bytes = "{\"id\":\"$prefix\"}\n".toByteArray(StandardCharsets.UTF_8)
                            pick.destination.write(bytes)
                            pick.gate.complete(
                                HealthHistoryExportResult(
                                    dataset = pick.dataset,
                                    filename = "health-${pick.manager ?: "default"}-${pick.dataset.slug}-history.ndjson",
                                    recordCount = 1,
                                    bytes = bytes.size.toLong(),
                                ),
                            )
                        }
                    }
                    6 -> {
                        if (pendingReads.isNotEmpty()) {
                            val pick = pendingReads.removeAt(rng.nextInt(pendingReads.size))
                            pick.gate.completeExceptionally(
                                HubFailure(HubError.Server, "HTTP 404", status = 404),
                            )
                        }
                    }
                }
                testScheduler.advanceUntilIdle()
                verifyInvariants(currentManager)
            }

            // Drain remaining pending gates in reverse order to test stale late responses.
            pendingReads.reversed().forEach { pick ->
                pick.gate.complete(
                    HealthHistoryPage(
                        changes = listOf(rowFor(pick.dataset, pick.manager, pick.after + 1)),
                        next = (pick.after + 1).toString(),
                        hasMore = false,
                    ),
                )
            }
            pendingExports.reversed().forEach { pick ->
                val prefix = "${pick.manager ?: "default"}:${pick.dataset.slug}:99"
                val bytes = "{\"id\":\"$prefix\"}\n".toByteArray(StandardCharsets.UTF_8)
                pick.destination.write(bytes)
                pick.gate.complete(
                    HealthHistoryExportResult(
                        dataset = pick.dataset,
                        filename = "health-${pick.manager ?: "default"}-${pick.dataset.slug}-history.ndjson",
                        recordCount = 1,
                        bytes = bytes.size.toLong(),
                    ),
                )
            }
            testScheduler.advanceUntilIdle()
            jobs.forEach { it.cancel() }
            verifyInvariants(currentManager)
        }
    }
}
