package persona.core.designsystem

import android.graphics.Bitmap
import androidx.compose.runtime.CompositionLocalProvider
import androidx.compose.runtime.getValue
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.setValue
import androidx.compose.ui.platform.LocalUriHandler
import androidx.compose.ui.platform.UriHandler
import androidx.compose.ui.test.assertIsDisplayed
import androidx.compose.ui.test.hasScrollToIndexAction
import androidx.compose.ui.test.isDialog
import androidx.compose.ui.test.junit4.createComposeRule
import androidx.compose.ui.test.onAllNodesWithTag
import androidx.compose.ui.test.onNodeWithTag
import androidx.compose.ui.test.onNodeWithText
import androidx.compose.ui.test.performClick
import androidx.compose.ui.test.performScrollToIndex
import androidx.test.ext.junit.runners.AndroidJUnit4
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertNull
import org.junit.Assert.assertTrue
import org.junit.Rule
import org.junit.Test
import org.junit.runner.RunWith
import org.robolectric.annotation.Config
import org.robolectric.annotation.GraphicsMode
import persona.core.contracts.DecisionVisualEvidence
import persona.core.contracts.DecisionVisualMetric
import persona.core.contracts.DecisionVisualScreenshot
import persona.core.contracts.MAX_DECISION_VISUAL_SCREENSHOTS
import persona.core.contracts.generated.TodoCardLink
import persona.core.contracts.generated.TodoCardLinkKind
import java.io.ByteArrayOutputStream
import java.util.concurrent.CopyOnWriteArrayList

@RunWith(AndroidJUnit4::class)
@Config(sdk = [35], qualifiers = "en-w400dp-h900dp-xhdpi")
@GraphicsMode(GraphicsMode.Mode.NATIVE)
class DecisionVisualEvidenceTest {
    @get:Rule val rule = createComposeRule()

    @Test
    fun projectCapsScreenshotsValidatesPathsAndMapsMetricTones() {
        val evidence = DecisionVisualEvidence(
            screenshots = List(6) { idx ->
                DecisionVisualScreenshot(
                    label = "Shot $idx",
                    imageUrl = "/api/v1/todos/t1/images/decision-2026-12-22T08:00:00Z-$idx",
                )
            },
            metrics = listOf(
                DecisionVisualMetric(metric = "Latency", before = "300ms", after = "150ms", delta = "-50%", status = "improved"),
                DecisionVisualMetric(metric = "Errors", before = "0", after = "3", delta = "+3", status = "regressed"),
                DecisionVisualMetric(metric = "Memory", before = "120MB", after = "140MB", delta = "+20MB", status = "warn"),
                DecisionVisualMetric(metric = "   ", before = "", after = ""),
            ),
            links = listOf(
                TodoCardLink(label = "Preview", url = "https://example.com/preview", kind = TodoCardLinkKind.Preview),
                TodoCardLink(label = "Unsafe", url = "javascript:alert(1)"),
            ),
        )

        val model = projectDecisionVisualEvidence(todoId = "t1", evidence = evidence)
        assertEquals(MAX_DECISION_VISUAL_SCREENSHOTS, model.screenshots.size)
        assertTrue(model.screenshots.all { !it.unavailable && it.parsedImage != null })

        // Foreign todoId causes imageUrl to be rejected and marked unavailable.
        val foreign = projectDecisionVisualEvidence(todoId = "t_other", evidence = evidence)
        assertTrue(foreign.screenshots.all { it.unavailable && it.parsedImage == null })

        assertEquals(3, model.metrics.size)
        assertEquals(Tone.Positive, model.metrics[0].tone)
        assertEquals(Tone.Danger, model.metrics[1].tone)
        assertEquals(Tone.Caution, model.metrics[2].tone)

        assertEquals(1, model.links.size)
        assertEquals("https://example.com/preview", model.links.single().url)
    }

    @Test
    fun rendersAuthenticatedScreenshotUnavailableMarkerMetricsAndLinks() {
        val loadedRequests = CopyOnWriteArrayList<Triple<String, String, String?>>()
        val openedUrls = mutableListOf<String>()
        val pngBytes = tinyPngBytes()

        val evidence = DecisionVisualEvidence(
            screenshots = listOf(
                DecisionVisualScreenshot(
                    label = "After fix",
                    caption = "Header aligned",
                    imageUrl = "/api/v1/todos/t1/images/decision-2026-12-22T08:15:30Z-0?manager=work",
                ),
                DecisionVisualScreenshot(
                    label = "Too big",
                    unavailable = true,
                    rejectedReason = "file_too_large",
                ),
                DecisionVisualScreenshot(
                    label = "Server unavailable only",
                    unavailable = true,
                ),
            ),
            metrics = listOf(
                DecisionVisualMetric(
                    metric = "Load time",
                    before = "500ms",
                    after = "250ms",
                    delta = "-50%",
                    status = "improved",
                ),
            ),
            links = listOf(
                TodoCardLink(
                    label = "Build report",
                    url = "https://example.com/report/1",
                    kind = TodoCardLinkKind.Report,
                ),
            ),
        )

        rule.setContent {
            PersonaTheme(darkTheme = false, reduceMotion = true) {
                CompositionLocalProvider(LocalUriHandler provides object : UriHandler {
                    override fun openUri(uri: String) {
                        openedUrls += uri
                    }
                }) {
                    DecisionVisualEvidenceSection(
                        todoId = "t1",
                        evidence = evidence,
                        manager = "fallback-mgr",
                        loadImageBytes = { todoId, imageId, manager ->
                            loadedRequests += Triple(todoId, imageId, manager)
                            pngBytes
                        },
                    )
                }
            }
        }

        rule.waitUntil(timeoutMillis = 5_000) {
            rule.onAllNodesWithTag("decision-visual-evidence-thumb-0").fetchSemanticsNodes().isNotEmpty()
        }
        rule.onNodeWithTag("decision-visual-evidence").assertIsDisplayed()
        rule.onNodeWithTag("decision-visual-evidence-thumb-0").assertIsDisplayed()
        rule.onNodeWithText("After fix").assertIsDisplayed()
        rule.onNodeWithText("Header aligned").assertIsDisplayed()
        rule.onNodeWithTag("decision-visual-evidence-unavailable-1").assertIsDisplayed()
        rule.onNodeWithText("Unavailable (file_too_large)").assertIsDisplayed()
        rule.onNodeWithTag("decision-visual-evidence-unavailable-2").assertIsDisplayed()
        rule.onNodeWithText("Image unavailable").assertIsDisplayed()
        rule.onNodeWithTag("decision-visual-evidence-metrics").assertIsDisplayed()
        rule.onNodeWithText("Load time").assertIsDisplayed()
        rule.onNodeWithText("500ms → 250ms").assertIsDisplayed()
        rule.onNodeWithText("-50%").assertIsDisplayed()
        rule.onNodeWithTag("decision-visual-evidence-links").assertIsDisplayed()

        rule.onNodeWithText("Build report").performClick()
        assertEquals(listOf("https://example.com/report/1"), openedUrls)
        assertEquals(
            listOf(Triple("t1", "decision-2026-12-22T08:15:30Z-0", "work")),
            loadedRequests,
        )
    }

    @Test
    fun isolatesScreenshotCacheWhenSwitchingLoaderOnlyForSamePath() {
        val pngA = tinyPngBytes()
        val pngB = tinyPngBytes()
        val callsA = CopyOnWriteArrayList<String>()
        val callsB = CopyOnWriteArrayList<String>()
        val loaderA: suspend (String, String, String?) -> ByteArray = { _, imageId, manager ->
            callsA += "${manager.orEmpty()}:$imageId"
            pngA
        }
        val loaderB: suspend (String, String, String?) -> ByteArray = { _, imageId, manager ->
            callsB += "${manager.orEmpty()}:$imageId"
            pngB
        }

        val evidence = DecisionVisualEvidence(
            screenshots = listOf(
                DecisionVisualScreenshot(
                    label = "Shared path",
                    imageUrl = "/api/v1/todos/t1/images/decision-2026-12-22T08:15:30Z-0",
                ),
            ),
        )

        var activeLoader by mutableStateOf(loaderA)

        rule.setContent {
            PersonaTheme(darkTheme = false, reduceMotion = true) {
                DecisionVisualEvidenceSection(
                    todoId = "t1",
                    evidence = evidence,
                    manager = "hub-a",
                    loadImageBytes = activeLoader,
                )
            }
        }

        waitForAsync({ "initial loaderA screenshot load (callsA=${callsA.size})" }) {
            callsA.size == 1 && rule.onAllNodesWithTag("decision-visual-evidence-thumb-0").fetchSemanticsNodes().isNotEmpty()
        }
        assertEquals(listOf("hub-a:decision-2026-12-22T08:15:30Z-0"), callsA)
        assertTrue(callsB.isEmpty())

        // Switch ONLY the loader while keeping manager and path identical.
        activeLoader = loaderB

        waitForAsync({ "loaderB screenshot load (callsB=${callsB.size})" }) {
            callsB.size == 1 && rule.onAllNodesWithTag("decision-visual-evidence-thumb-0").fetchSemanticsNodes().isNotEmpty()
        }
        assertEquals(listOf("hub-a:decision-2026-12-22T08:15:30Z-0"), callsB)
    }

    @Test
    fun isolatesScreenshotCacheWhenSwitchingManagerOnlyForSamePath() {
        val png = tinyPngBytes()
        val calls = CopyOnWriteArrayList<String>()
        val loader: suspend (String, String, String?) -> ByteArray = { _, imageId, manager ->
            calls += "${manager.orEmpty()}:$imageId"
            png
        }

        val evidence = DecisionVisualEvidence(
            screenshots = listOf(
                DecisionVisualScreenshot(
                    label = "Shared path",
                    imageUrl = "/api/v1/todos/t1/images/decision-2026-12-22T08:15:30Z-0",
                ),
            ),
        )

        var activeManager by mutableStateOf("hub-a")

        rule.setContent {
            PersonaTheme(darkTheme = false, reduceMotion = true) {
                DecisionVisualEvidenceSection(
                    todoId = "t1",
                    evidence = evidence,
                    manager = activeManager,
                    loadImageBytes = loader,
                )
            }
        }

        waitForAsync({ "initial hub-a screenshot load (calls=${calls.size})" }) {
            calls.size == 1 && rule.onAllNodesWithTag("decision-visual-evidence-thumb-0").fetchSemanticsNodes().isNotEmpty()
        }
        assertEquals(listOf("hub-a:decision-2026-12-22T08:15:30Z-0"), calls)

        // Switch ONLY the manager while keeping loader and path identical.
        activeManager = "hub-b"

        waitForAsync({ "hub-b screenshot load (calls=${calls.size})" }) {
            calls.size == 2 && rule.onAllNodesWithTag("decision-visual-evidence-thumb-0").fetchSemanticsNodes().isNotEmpty()
        }
        assertEquals(
            listOf(
                "hub-a:decision-2026-12-22T08:15:30Z-0",
                "hub-b:decision-2026-12-22T08:15:30Z-0",
            ),
            calls,
        )
    }

    @Test
    fun preservesFirstScreenshotWhenSecondScreenshotIsAppended() {
        val png = tinyPngBytes()
        val calls = CopyOnWriteArrayList<String>()
        val loader: suspend (String, String, String?) -> ByteArray = { _, imageId, _ ->
            calls += imageId
            png
        }
        val shot0 = DecisionVisualScreenshot(
            label = "First shot",
            caption = "Before refresh",
            imageUrl = "/api/v1/todos/t1/images/decision-2026-12-22T08:15:30Z-0",
        )
        val shot1 = DecisionVisualScreenshot(
            label = "Second shot",
            imageUrl = "/api/v1/todos/t1/images/decision-2026-12-22T08:15:30Z-1",
        )

        var evidence by mutableStateOf(DecisionVisualEvidence(screenshots = listOf(shot0)))

        rule.setContent {
            PersonaTheme(darkTheme = false, reduceMotion = true) {
                DecisionVisualEvidenceSection(
                    todoId = "t1",
                    evidence = evidence,
                    loadImageBytes = loader,
                )
            }
        }

        rule.waitUntil(timeoutMillis = 5_000) {
            rule.onAllNodesWithTag("decision-visual-evidence-thumb-0").fetchSemanticsNodes().isNotEmpty()
        }
        assertEquals(listOf("decision-2026-12-22T08:15:30Z-0"), calls)

        // Update caption on shot 0 and append shot 1: shot 0 must remain displayed without refetching.
        rule.runOnIdle {
            evidence = DecisionVisualEvidence(
                screenshots = listOf(shot0.copy(caption = "Updated caption"), shot1),
            )
        }

        rule.waitUntil(timeoutMillis = 5_000) {
            rule.onAllNodesWithTag("decision-visual-evidence-thumb-0").fetchSemanticsNodes().isNotEmpty() &&
                rule.onAllNodesWithTag("decision-visual-evidence-thumb-1").fetchSemanticsNodes().isNotEmpty()
        }
        rule.onNodeWithTag("decision-visual-evidence-thumb-0").assertIsDisplayed()
        rule.onNodeWithTag("decision-visual-evidence-thumb-1").assertIsDisplayed()
        assertEquals(
            listOf(
                "decision-2026-12-22T08:15:30Z-0",
                "decision-2026-12-22T08:15:30Z-1",
            ),
            calls,
        )
    }

    @Test
    fun viewerFollowsThePagedToScreenshotAcrossRefreshAndClosesWhenItIsRemoved() {
        val screenshots = List(2) { index ->
            DecisionVisualScreenshot(
                label = "Shot $index",
                imageUrl = "/api/v1/todos/t1/images/decision-2026-12-22T08:15:30Z-$index",
            )
        }
        val png = tinyPngBytes()
        val loader: suspend (String, String, String?) -> ByteArray = { _, _, _ -> png }
        var evidence by mutableStateOf(DecisionVisualEvidence(screenshots = screenshots))
        rule.setContent {
            PersonaTheme(darkTheme = false, reduceMotion = true) {
                DecisionVisualEvidenceSection(todoId = "t1", evidence = evidence, loadImageBytes = loader)
            }
        }

        rule.waitUntil(timeoutMillis = 5_000) {
            rule.onAllNodesWithTag("decision-visual-evidence-thumb-0").fetchSemanticsNodes().isNotEmpty()
        }
        rule.onNodeWithTag("decision-visual-evidence-thumb-0").performClick()
        rule.onNode(hasScrollToIndexAction()).performScrollToIndex(1)
        rule.onNodeWithText("2 / 2").assertIsDisplayed()

        rule.runOnIdle { evidence = DecisionVisualEvidence(screenshots = screenshots.reversed()) }
        rule.onNodeWithText("1 / 2").assertIsDisplayed()
        rule.runOnIdle { evidence = DecisionVisualEvidence(screenshots = screenshots.take(1)) }
        rule.onNode(isDialog()).assertDoesNotExist()
    }

    @Test
    fun rendersNothingWhenVisualEvidenceIsNullOrEmpty() {
        rule.setContent {
            PersonaTheme(darkTheme = false, reduceMotion = true) {
                DecisionVisualEvidenceSection(
                    todoId = "t1",
                    evidence = DecisionVisualEvidence(),
                )
            }
        }
        rule.onNodeWithTag("decision-visual-evidence").assertDoesNotExist()
        assertFalse(DecisionVisualEvidence().hasAny)
        assertNull(projectDecisionVisualEvidence("t1", null).screenshots.firstOrNull())
    }

    // Off-main-thread image loading (Dispatchers.IO/Default) needs idle + real-time sleeps in Robolectric;
    // waitUntil alone can spin without letting background dispatchers finish (see FileThumbnailIconTest).
    private fun waitForAsync(label: () -> String, timeoutMs: Long = 5_000L, condition: () -> Boolean) {
        val deadline = System.nanoTime() + timeoutMs * 1_000_000L
        while (System.nanoTime() < deadline) {
            rule.waitForIdle()
            if (condition()) return
            Thread.sleep(50)
        }
        rule.waitForIdle()
        assertTrue("Timed out waiting for ${label()}", condition())
    }

    private fun tinyPngBytes(): ByteArray {
        val bmp = Bitmap.createBitmap(4, 4, Bitmap.Config.ARGB_8888)
        val out = ByteArrayOutputStream()
        bmp.compress(Bitmap.CompressFormat.PNG, 100, out)
        return out.toByteArray()
    }
}
