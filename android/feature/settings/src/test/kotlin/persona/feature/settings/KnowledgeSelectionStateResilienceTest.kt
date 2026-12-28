package persona.feature.settings

import persona.core.designsystem.R as DesignSystemR
import androidx.test.ext.junit.runners.AndroidJUnit4
import kotlinx.coroutines.CancellationException
import kotlinx.coroutines.CompletableDeferred
import kotlinx.coroutines.CoroutineScope
import kotlinx.coroutines.CoroutineStart
import kotlinx.coroutines.cancelAndJoin
import kotlinx.coroutines.flow.Flow
import kotlinx.coroutines.flow.emptyFlow
import kotlinx.coroutines.launch
import kotlinx.coroutines.runBlocking
import kotlinx.serialization.json.JsonObject
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertNotNull
import org.junit.Assert.assertNull
import org.junit.Assert.assertTrue
import org.junit.Test
import org.junit.runner.RunWith
import org.robolectric.RuntimeEnvironment
import org.robolectric.annotation.Config
import persona.core.contracts.api.KnowledgeDetail
import persona.core.contracts.api.KnowledgeEntry
import persona.core.contracts.api.KnowledgeList
import persona.core.contracts.api.KnowledgeSelection
import persona.core.contracts.api.KnowledgeSelectionCandidate
import persona.core.contracts.api.KnowledgeSelectionCandidates
import persona.core.contracts.api.KnowledgeSelectionChange
import persona.core.hub.HubError
import persona.core.hub.HubFailure
import java.io.IOException
import java.net.SocketTimeoutException

private class GatedSelection(initial: JsonObject) : KnowledgeSelection {
    override val changes: Flow<KnowledgeSelectionChange> = emptyFlow()
    var stored = initial
    var readGate: CompletableDeferred<Unit>? = null
    var putGate: CompletableDeferred<Unit>? = null
    var documentsGate: CompletableDeferred<Unit>? = null
    var documentGate: CompletableDeferred<Unit>? = null
    val candidatesGates = mutableMapOf<String, CompletableDeferred<Unit>>()
    val candidatesStarted = mutableListOf<String>()
    var readFailure: Exception? = null
    var putFailure: Exception? = null
    var candidatesFailure: Exception? = null
    var documentsFailure: Exception? = null
    var documentFailure: Exception? = null
    var externalAfterPut: JsonObject? = null
    var candidatesResult: KnowledgeSelectionCandidates? = null
    val candidatesBySource = mutableMapOf<String, KnowledgeSelectionCandidates>()
    var documentsResult = KnowledgeList()
    val details = mutableMapOf<String, KnowledgeDetail>()
    val calls = mutableListOf<String>()
    val puts = mutableListOf<JsonObject>()
    var readCalls = 0
    var putCalls = 0
    var candidatesCalls = 0
    var documentsCalls = 0
    var documentCalls = 0

    override suspend fun selection(): JsonObject {
        calls += "GET"
        readCalls++
        readGate?.await()
        readFailure?.let { throw it }
        return stored
    }

    override suspend fun put(document: JsonObject): JsonObject {
        calls += "PUT"
        putCalls++
        puts += document
        putGate?.await()
        putFailure?.let { throw it }
        stored = document
        externalAfterPut?.let { stored = it }
        return document
    }

    override suspend fun candidates(source: String): KnowledgeSelectionCandidates {
        calls += "CANDIDATES $source"
        candidatesCalls++
        candidatesStarted += source
        candidatesGates[source]?.await()
        candidatesFailure?.let { throw it }
        return candidatesBySource[source] ?: candidatesResult ?: KnowledgeSelectionCandidates(source = source)
    }

    override suspend fun documents(): KnowledgeList {
        calls += "DOCUMENTS"
        documentsCalls++
        documentsGate?.await()
        documentsFailure?.let { throw it }
        return documentsResult
    }

    override suspend fun document(id: String): KnowledgeDetail {
        calls += "DOCUMENT $id"
        documentCalls++
        documentGate?.await()
        documentFailure?.let { throw it }
        return details.getValue(id)
    }
}

@RunWith(AndroidJUnit4::class)
@Config(sdk = [35], qualifiers = "en")
class KnowledgeSelectionStateResilienceTest {
    private val res = RuntimeEnvironment.getApplication().resources
    private val unreachable get() = res.getString(DesignSystemR.string.designsystem_reason_unreachable)
    private val failedRetry get() = res.getString(DesignSystemR.string.designsystem_feedback_failed_retry)

    private fun readFailed(reason: String) = res.getString(R.string.settings_knowledge_selection_read_failed, reason)
    private fun saveFailed(reason: String) = res.getString(R.string.settings_knowledge_selection_save_failed, reason)
    private fun pickerFailed(reason: String) = res.getString(R.string.settings_knowledge_selection_picker_failed, reason)

    private fun assertHasReason(message: String?, reason: String) {
        assertNotNull("message must be present", message)
        assertTrue("message '$message' must contain reason '$reason'", message!!.contains(reason))
    }

    private fun transportFailure(): HubFailure = HubFailure.from(IOException("connection reset")).also {
        assertEquals(HubError.Transport, it.kind)
    }

    private fun timeoutFailure(): HubFailure = HubFailure.from(SocketTimeoutException("read timed out")).also {
        assertEquals(HubError.Timeout, it.kind)
    }

    private suspend fun CoroutineScope.assertReturnsWhileInFlight(name: String, block: suspend () -> Unit) {
        var returned = false
        val job = launch(start = CoroutineStart.UNDISPATCHED) {
            block()
            returned = true
        }
        try {
            assertTrue("$name must return before the in-flight request is released", job.isCompleted)
            assertFalse("$name must not be cancelled", job.isCancelled)
            assertTrue("$name must return normally", returned)
        } finally {
            job.cancelAndJoin()
        }
    }

    private suspend fun CoroutineScope.assertReturnsWhileInFlight(
        name: String,
        expected: Boolean,
        block: suspend () -> Boolean,
    ) {
        var result: Boolean? = null
        val job = launch(start = CoroutineStart.UNDISPATCHED) { result = block() }
        try {
            assertTrue("$name must return before the in-flight request is released", job.isCompleted)
            assertFalse("$name must not be cancelled", job.isCancelled)
            assertEquals(expected, result)
        } finally {
            job.cancelAndJoin()
        }
    }

    @Test fun loadCancellationClearsLoadingAndAllowsNextLoad() = runBlocking {
        val api = GatedSelection(KnowledgeSelectionDocument.defaults().root)
        val model = KnowledgeSelectionModel(api)
        api.readGate = CompletableDeferred()
        var observed: Throwable? = null
        val job = launch(start = CoroutineStart.UNDISPATCHED) {
            try {
                model.load()
            } catch (error: CancellationException) {
                observed = error
                throw error
            }
        }
        assertTrue(model.state.value.loading)
        assertReturnsWhileInFlight("concurrent knowledge load") { model.load() }
        assertEquals(1, api.readCalls)
        job.cancelAndJoin()
        assertTrue(observed is CancellationException)
        assertFalse(model.state.value.loading)
        assertNull(model.state.value.document)
        assertNull(model.state.value.readError)

        api.readGate = null
        model.load()
        assertNotNull(model.state.value.document)
        assertEquals(2, api.readCalls)
        assertFalse(model.state.value.loading)
    }

    @Test fun editCancellationDuringPutRestoresDocumentAndClearsSaving() = runBlocking {
        val original = KnowledgeSelectionDocument.defaults()
        val api = GatedSelection(original.root)
        val model = KnowledgeSelectionModel(api)
        model.load()
        api.putGate = CompletableDeferred()
        var observed: Throwable? = null
        val job = launch(start = CoroutineStart.UNDISPATCHED) {
            try {
                model.edit { it.setRuleOn(KnowledgeSelectionPart.Messages, "mentions", false) }
            } catch (error: CancellationException) {
                observed = error
                throw error
            }
        }
        assertTrue(model.state.value.saving)
        assertFalse(model.state.value.document!!.rule(KnowledgeSelectionPart.Messages, "mentions")!!.on)
        assertEquals(1, api.putCalls)
        job.cancelAndJoin()
        assertTrue(observed is CancellationException)
        assertFalse(model.state.value.saving)
        assertEquals(original.root, model.state.value.document!!.root)
        assertNull(model.state.value.saveError)
        assertNull(model.state.value.readError)
        assertFalse(model.state.value.readOnly)

        api.putGate = null
        assertTrue(model.edit { it.setRuleOn(KnowledgeSelectionPart.Messages, "mentions", false) })
        assertEquals(2, api.putCalls)
        assertEquals(2, api.puts.size)
        val retried = KnowledgeSelectionDocument(api.puts.last())
        assertFalse(retried.rule(KnowledgeSelectionPart.Messages, "mentions")!!.on)
        assertEquals(api.puts.last(), api.stored)
        assertFalse(model.state.value.document!!.rule(KnowledgeSelectionPart.Messages, "mentions")!!.on)
        assertFalse(model.state.value.saving)
    }

    @Test fun editCancellationDuringFreshReadRestoresWithoutPut() = runBlocking {
        val original = KnowledgeSelectionDocument.defaults()
        val api = GatedSelection(original.root)
        val model = KnowledgeSelectionModel(api)
        model.load()
        api.readGate = CompletableDeferred()
        var observed: Throwable? = null
        val job = launch(start = CoroutineStart.UNDISPATCHED) {
            try {
                model.edit { it.setRuleOn(KnowledgeSelectionPart.Messages, "mentions", false) }
            } catch (error: CancellationException) {
                observed = error
                throw error
            }
        }
        assertTrue(model.state.value.saving)
        assertFalse(model.state.value.document!!.rule(KnowledgeSelectionPart.Messages, "mentions")!!.on)
        assertEquals(0, api.putCalls)
        job.cancelAndJoin()
        assertTrue(observed is CancellationException)
        assertFalse(model.state.value.saving)
        assertEquals(original.root, model.state.value.document!!.root)
        assertTrue(api.puts.isEmpty())
    }

    @Test fun concurrentEditIsRefusedAndLoadDuringSaveReloadsAfterCompletion() = runBlocking {
        val original = KnowledgeSelectionDocument.defaults()
        val api = GatedSelection(original.root)
        val model = KnowledgeSelectionModel(api)
        model.load()

        api.putGate = CompletableDeferred()
        val save = launch(start = CoroutineStart.UNDISPATCHED) {
            model.edit { it.setRuleOn(KnowledgeSelectionPart.Messages, "mentions", false) }
        }
        assertTrue(model.state.value.saving)
        assertReturnsWhileInFlight("concurrent knowledge edit", false) {
            model.edit { it.setRuleOn(KnowledgeSelectionPart.Messages, "mine", false) }
        }
        assertEquals(1, api.putCalls)
        val readsBeforeDeferredReload = api.readCalls
        assertReturnsWhileInFlight("knowledge load during save") { model.load() }
        assertEquals(readsBeforeDeferredReload, api.readCalls)

        api.externalAfterPut = original
            .setRuleOn(KnowledgeSelectionPart.Messages, "mentions", false)
            .setRuleDays(KnowledgeSelectionPart.Messages, "group", 12)
            .root
        api.putGate?.complete(Unit)
        save.join()
        assertEquals(readsBeforeDeferredReload + 1, api.readCalls)
        assertFalse(model.state.value.saving)
        assertEquals(12, model.state.value.document!!.rule(KnowledgeSelectionPart.Messages, "group")!!.days)
        assertFalse(model.state.value.document!!.rule(KnowledgeSelectionPart.Messages, "mentions")!!.on)
    }

    @Test fun loadCandidatesCancellationAndStaleRequestKeepsNewLoading() = runBlocking {
        val api = GatedSelection(KnowledgeSelectionDocument.defaults().root)
        val model = KnowledgeSelectionModel(api)
        model.load()

        api.candidatesGates["messages"] = CompletableDeferred()
        api.candidatesStarted.clear()
        var observed: Throwable? = null
        val job = launch(start = CoroutineStart.UNDISPATCHED) {
            try {
                model.loadCandidates("messages")
            } catch (error: CancellationException) {
                observed = error
                throw error
            }
        }
        assertEquals(listOf("messages"), api.candidatesStarted)
        assertEquals("messages", model.state.value.candidateSource)
        assertTrue(model.state.value.candidatesLoading)
        job.cancelAndJoin()
        assertTrue(observed is CancellationException)
        assertFalse(model.state.value.candidatesLoading)
        assertNull(model.state.value.candidates)
        assertNull(model.state.value.candidateError)
        assertFalse(model.state.value.candidateUnavailable)

        val staleGate = CompletableDeferred<Unit>()
        val driveGate = CompletableDeferred<Unit>()
        api.candidatesGates["messages"] = staleGate
        api.candidatesGates["drive"] = driveGate
        api.candidatesBySource["messages"] = KnowledgeSelectionCandidates(source = "messages", cached = false)
        api.candidatesBySource["drive"] = KnowledgeSelectionCandidates(
            source = "drive",
            cached = true,
            chats = listOf(
                KnowledgeSelectionCandidate(id = "chat-1", name = "Design", kind = "group", source = "drive", read = "none"),
            ),
        )
        api.candidatesStarted.clear()
        val staleJob = launch(start = CoroutineStart.UNDISPATCHED) { model.loadCandidates("messages") }
        assertEquals(listOf("messages"), api.candidatesStarted)
        assertTrue(model.state.value.candidatesLoading)
        val newJob = launch(start = CoroutineStart.UNDISPATCHED) { model.loadCandidates("drive") }
        assertEquals(listOf("messages", "drive"), api.candidatesStarted)
        assertEquals("drive", model.state.value.candidateSource)
        assertTrue(model.state.value.candidatesLoading)
        assertNull(model.state.value.candidates)
        staleGate.complete(Unit)
        staleJob.join()
        assertFalse(staleJob.isCancelled)
        assertEquals("drive", model.state.value.candidateSource)
        assertTrue("releasing the stale request must not clear the new request's loading", model.state.value.candidatesLoading)
        assertNull(model.state.value.candidates)
        driveGate.complete(Unit)
        newJob.join()
        assertEquals("drive", model.state.value.candidateSource)
        assertTrue(model.state.value.candidates!!.cached)
        assertEquals(listOf("chat-1"), model.state.value.candidates!!.chats.map { it.id })
        assertFalse(model.state.value.candidatesLoading)

        val oldGate = CompletableDeferred<Unit>()
        val freshGate = CompletableDeferred<Unit>()
        api.candidatesGates["messages"] = oldGate
        api.candidatesGates["drive"] = freshGate
        api.candidatesBySource["drive"] = KnowledgeSelectionCandidates(
            source = "drive",
            cached = false,
            chats = listOf(
                KnowledgeSelectionCandidate(id = "chat-2", name = "Plan", kind = "group", source = "drive", read = "none"),
            ),
        )
        api.candidatesStarted.clear()
        var oldObserved: Throwable? = null
        val oldJob = launch(start = CoroutineStart.UNDISPATCHED) {
            try {
                model.loadCandidates("messages")
            } catch (error: CancellationException) {
                oldObserved = error
                throw error
            }
        }
        assertEquals(listOf("messages"), api.candidatesStarted)
        assertTrue(model.state.value.candidatesLoading)
        val freshJob = launch(start = CoroutineStart.UNDISPATCHED) { model.loadCandidates("drive") }
        assertEquals(listOf("messages", "drive"), api.candidatesStarted)
        assertEquals("drive", model.state.value.candidateSource)
        assertTrue(model.state.value.candidatesLoading)
        oldJob.cancelAndJoin()
        assertTrue(oldObserved is CancellationException)
        assertEquals("drive", model.state.value.candidateSource)
        assertTrue("cancelling the stale request must not clear the new request's loading", model.state.value.candidatesLoading)
        assertNull(model.state.value.candidates)
        freshGate.complete(Unit)
        freshJob.join()
        assertEquals("drive", model.state.value.candidateSource)
        assertFalse(model.state.value.candidates!!.cached)
        assertEquals(listOf("chat-2"), model.state.value.candidates!!.chats.map { it.id })
        assertFalse(model.state.value.candidatesLoading)
    }

    @Test fun loadDocumentsConcurrentRefreshIsSingleFlightAndCancellationClearsLoading() = runBlocking {
        val api = GatedSelection(KnowledgeSelectionDocument.defaults().root)
        val model = KnowledgeSelectionModel(api)
        api.documentsGate = CompletableDeferred()
        api.documentsResult = KnowledgeList(
            items = listOf(KnowledgeEntry(kind = "docs", id = "doc-1", name = "Doc One")),
        )
        var observed: Throwable? = null
        val job = launch(start = CoroutineStart.UNDISPATCHED) {
            try {
                model.loadDocuments()
            } catch (error: CancellationException) {
                observed = error
                throw error
            }
        }
        assertTrue(model.state.value.documentsLoading)
        assertReturnsWhileInFlight("concurrent documents load") { model.loadDocuments() }
        assertEquals(1, api.documentsCalls)
        job.cancelAndJoin()
        assertTrue(observed is CancellationException)
        assertFalse(model.state.value.documentsLoading)
        assertNull(model.state.value.documents)
        assertNull(model.state.value.documentsError)

        api.documentsGate = null
        model.loadDocuments()
        assertEquals(2, api.documentsCalls)
        assertEquals(listOf("doc-1"), model.state.value.documents?.map { it.id })
        assertFalse(model.state.value.documentsLoading)
    }

    @Test fun documentItemAndAvailabilityCancellationPropagateWithoutStateDamage() = runBlocking {
        val api = GatedSelection(KnowledgeSelectionDocument.defaults().root)
        val model = KnowledgeSelectionModel(api)
        model.load()
        api.details["doc-1"] = KnowledgeDetail(kind = "docs", id = "doc-1", path = "docs/doc-1.md")
        api.documentGate = CompletableDeferred()
        var observed: Throwable? = null
        val itemJob = launch(start = CoroutineStart.UNDISPATCHED) {
            try {
                model.documentItem(KnowledgeEntry(kind = "docs", id = "doc-1", name = "Doc One"))
            } catch (error: CancellationException) {
                observed = error
                throw error
            }
        }
        itemJob.cancelAndJoin()
        assertTrue(observed is CancellationException)
        assertNull(model.state.value.documentsError)
        assertEquals(1, api.documentCalls)

        val availability = KnowledgeSelectionAvailability(api)
        availability.probe()
        assertEquals(true, availability.state.value)
        api.readGate = CompletableDeferred()
        observed = null
        val probeJob = launch(start = CoroutineStart.UNDISPATCHED) {
            try {
                availability.probe()
            } catch (error: CancellationException) {
                observed = error
                throw error
            }
        }
        probeJob.cancelAndJoin()
        assertTrue(observed is CancellationException)
        assertEquals(true, availability.state.value)
    }

    @Test fun readFailuresUsePlainWordsForServerAndTransportErrors() = runBlocking {
        val api = GatedSelection(KnowledgeSelectionDocument.defaults().root)
        val model = KnowledgeSelectionModel(api)
        api.readFailure = HubFailure(HubError.Server, "HTTP 503", 503)
        model.load()
        assertEquals(readFailed(failedRetry), model.state.value.readError?.resolve(res))
        assertHasReason(model.state.value.readError?.resolve(res), failedRetry)
        assertFalse(model.state.value.loading)
        assertFalse(model.state.value.unsupported)

        api.readFailure = transportFailure()
        model.load()
        assertEquals(readFailed(unreachable), model.state.value.readError?.resolve(res))
        assertHasReason(model.state.value.readError?.resolve(res), unreachable)

        api.readFailure = timeoutFailure()
        model.load()
        assertEquals(readFailed(unreachable), model.state.value.readError?.resolve(res))
        assertHasReason(model.state.value.readError?.resolve(res), unreachable)

        api.readFailure = null
        model.load()
        assertNull(model.state.value.readError)
        assertNotNull(model.state.value.document)
    }

    @Test fun saveFailuresUsePlainWordsForServerAndTransportErrors() = runBlocking {
        val original = KnowledgeSelectionDocument.defaults()
        val api = GatedSelection(original.root)
        val model = KnowledgeSelectionModel(api)
        model.load()

        api.putFailure = HubFailure(HubError.Server, "HTTP 502", 502)
        assertFalse(model.edit { it.setRuleOn(KnowledgeSelectionPart.Messages, "mentions", false) })
        assertEquals(saveFailed(failedRetry), model.state.value.saveError?.resolve(res))
        assertHasReason(model.state.value.saveError?.resolve(res), failedRetry)
        assertEquals(original.root, model.state.value.document!!.root)
        assertFalse(model.state.value.saving)

        api.putFailure = transportFailure()
        assertFalse(model.edit { it.setRuleOn(KnowledgeSelectionPart.Messages, "mentions", false) })
        assertEquals(saveFailed(unreachable), model.state.value.saveError?.resolve(res))
        assertHasReason(model.state.value.saveError?.resolve(res), unreachable)
        assertEquals(original.root, model.state.value.document!!.root)
        assertFalse(model.state.value.saving)

        api.putFailure = timeoutFailure()
        assertFalse(model.edit { it.setRuleOn(KnowledgeSelectionPart.Messages, "mentions", false) })
        assertEquals(saveFailed(unreachable), model.state.value.saveError?.resolve(res))
        assertHasReason(model.state.value.saveError?.resolve(res), unreachable)
        assertEquals(original.root, model.state.value.document!!.root)
        assertFalse(model.state.value.saving)
    }

    @Test fun pickerFailuresUsePlainWordsForServerAndTransportErrors() = runBlocking {
        val api = GatedSelection(KnowledgeSelectionDocument.defaults().root)
        val model = KnowledgeSelectionModel(api)
        model.load()

        api.candidatesFailure = HubFailure(HubError.Server, "HTTP 503", 503)
        model.loadCandidates("messages")
        assertEquals(pickerFailed(failedRetry), model.state.value.candidateError?.resolve(res))
        assertHasReason(model.state.value.candidateError?.resolve(res), failedRetry)
        assertFalse(model.state.value.candidatesLoading)

        api.candidatesFailure = transportFailure()
        model.loadCandidates("messages")
        assertEquals(pickerFailed(unreachable), model.state.value.candidateError?.resolve(res))
        assertHasReason(model.state.value.candidateError?.resolve(res), unreachable)

        api.candidatesFailure = timeoutFailure()
        model.loadCandidates("messages")
        assertEquals(pickerFailed(unreachable), model.state.value.candidateError?.resolve(res))
        assertHasReason(model.state.value.candidateError?.resolve(res), unreachable)

        api.candidatesFailure = null
        api.documentsFailure = HubFailure(HubError.Server, "HTTP 500", 500)
        model.loadDocuments()
        assertEquals(pickerFailed(failedRetry), model.state.value.documentsError?.resolve(res))
        assertHasReason(model.state.value.documentsError?.resolve(res), failedRetry)
        assertFalse(model.state.value.documentsLoading)

        api.documentsFailure = transportFailure()
        model.loadDocuments()
        assertEquals(pickerFailed(unreachable), model.state.value.documentsError?.resolve(res))
        assertHasReason(model.state.value.documentsError?.resolve(res), unreachable)

        api.documentsFailure = timeoutFailure()
        model.loadDocuments()
        assertEquals(pickerFailed(unreachable), model.state.value.documentsError?.resolve(res))
        assertHasReason(model.state.value.documentsError?.resolve(res), unreachable)
    }
}
