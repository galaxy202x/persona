package persona.spacepro

import kotlinx.coroutines.CompletableDeferred
import kotlinx.coroutines.async
import kotlinx.coroutines.flow.MutableStateFlow
import kotlinx.coroutines.runBlocking
import kotlinx.coroutines.withTimeout
import kotlinx.serialization.json.buildJsonObject
import kotlinx.serialization.json.put
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertNull
import org.junit.Assert.assertSame
import org.junit.Assert.assertTrue
import org.junit.Test
import persona.core.contracts.Fold
import persona.core.contracts.HubScope
import persona.core.contracts.ImagePayload
import persona.core.contracts.Interaction
import persona.core.contracts.Item
import persona.core.contracts.ItemsResponse
import persona.core.contracts.Machine
import persona.core.contracts.Resolution
import persona.core.contracts.Session
import persona.core.contracts.SessionKey
import persona.core.contracts.api.ChatTransport
import persona.core.contracts.api.ItemsQuery
import persona.spacepro.state.OptimisticMessage
import persona.spacepro.state.OptimisticStatus
import persona.spacepro.state.SessionItemsLoadState
import persona.spacepro.state.SpatialDictationOwner
import persona.spacepro.state.SpatialHubRuntime
import persona.spacepro.state.SpatialUiState
import persona.spacepro.state.SpatialWorkRead
import persona.spacepro.state.TranscriptRow
import persona.spacepro.state.inTranscriptOrder
import persona.spacepro.state.projectTranscriptRows
import persona.spacepro.state.readSpatialWorkPage
import persona.spacepro.state.resolve
import persona.spacepro.state.workDisclosureKey
import persona.spacepro.ui.WORK_CHUNK
import persona.spacepro.ui.workReplyPreviews
import persona.spacepro.ui.workTextChunk

class SpaceProWorkHistoryTest {
    private val session = SessionKey("desk", "chat")
    private val prompt = Item("first#0", 10, role = "user", kind = "text", text = "Check the agenda")
    private val narration = Item("first#1", 10, role = "assistant", kind = "text", text = "Checking dates", narration = true)
    private val call = Item("call", 11, role = "assistant", kind = "tool_use", toolName = "Calendar",
        toolInput = buildJsonObject { put("day", "tomorrow") })
    private val result = Item("last#0", 12, kind = "tool_result", text = "Long output ".repeat(40), isError = true)
    private val answer = Item("last#1", 12, role = "assistant", kind = "text", text = "No events")
    private val fold = Item("fold:first#1", 10, kind = "fold",
        fold = Fold(items = 3, tools = 1, thoughts = 1, throughSeq = 12, throughId = "last#0"))
    private val request = SpatialWorkRead.Range(fold, "edition")

    @Test fun replayAfterAnAnswerFromTheSameLineKeepsTheOriginalBlockOrder() {
        val use = call.copy(id = "line#8", seq = 11)
        val thought = Item("line#9", 11, role = "assistant", kind = "thinking", text = "Considering dates")
        val output = result.copy(id = "line#10", seq = 11)
        val reply = answer.copy(id = "line#11", seq = 11)
        val replay = Item("fold:line#8", 11, kind = "fold",
            fold = Fold(items = 3, throughSeq = 11, throughId = "line#10"))
        val original = listOf(use, thought, output, reply)
        assertSame(original, inTranscriptOrder(original))
        val rows = projectTranscriptRows(original + replay, emptyList())
        assertEquals(2, rows.size)
        assertSame(replay, (rows.first() as TranscriptRow.ToolGroupRow).steps.single().record)
        assertEquals(reply.text, (rows.last() as TranscriptRow.MessageRow).text)
        val page = checkNotNull(SpatialWorkRead.Range(replay, null).resolve(ItemsResponse(original.reversed())))
        assertEquals(listOf(use.id, thought.id, output.id), page.steps.map { it.id })
    }

    @Test fun replayEnclosingASmallerFoldCountsEachRecordOnce() {
        val earlier = Item("fold:call", 11, kind = "fold",
            fold = Fold(items = 2, throughSeq = 12, throughId = "last#0"))
        val rows = projectTranscriptRows(listOf(prompt, narration, earlier, answer, fold), emptyList())
        val group = rows[1] as TranscriptRow.ToolGroupRow
        assertEquals(3, group.stepCount)
        assertSame(fold, group.steps.single().record)
        assertEquals(answer.text, (rows.last() as TranscriptRow.MessageRow).text)
    }

    @Test fun latestPublicUpdateRemainsVisibleUntilTheAnswerReplacesIt() {
        fun previews(vararg items: Item) = workReplyPreviews(projectTranscriptRows(items.toList(), emptyList()))
        val newer = narration.copy(id = "new", seq = 12, text = "Checking a second calendar")
        val quiet = newer.copy(id = "quiet", seq = 13, text = "No changes", codexHeartbeatQuiet = true)
        val standalone = projectTranscriptRows(listOf(prompt, narration), emptyList())
        val update = standalone.last() as TranscriptRow.MessageRow
        assertEquals(narration.text, update.text)
        assertFalse(update.starEligible)
        assertTrue(workReplyPreviews(standalone).isEmpty())
        assertEquals(listOf(narration.text), previews(prompt, narration, call).values.toList())
        assertEquals(listOf(newer.text), previews(prompt, narration, call, newer).values.toList())
        assertTrue(previews(prompt, narration, call, result, answer).isEmpty())
        assertTrue(previews(prompt, fold, answer).isEmpty())
        assertTrue(previews(prompt, quiet).isEmpty())
    }

    @Test fun interruptedUpdateSurvivesALateToolResultAndTheNextTurnsAnswer() {
        val stop = Item("stop", 12, role = "system", kind = "notice", text = "Interrupted")
        val next = prompt.copy(id = "next", seq = 13, text = "Look for a different date")
        val late = result.copy(id = "late", seq = 14)
        val newer = narration.copy(id = "progress", seq = 15, text = "Checking the new date")
        val items = listOf(prompt, narration, call, stop, next, late, newer)
        val running = workReplyPreviews(projectTranscriptRows(items, emptyList()))
        assertEquals(setOf(narration.text, newer.text), running.values.toSet())
        val done = workReplyPreviews(projectTranscriptRows(items + answer.copy(seq = 16), emptyList()))
        assertEquals(listOf(narration.text), done.values.toList())
    }

    @Test fun liveNarrationAndActionsShareOneLineWithTheReplayedFold() {
        val live = projectTranscriptRows(listOf(prompt, narration, call, result, answer), emptyList())
        assertEquals(3, live.size)
        val work = live[1] as TranscriptRow.ToolGroupRow
        assertEquals(listOf(narration, call, result), work.steps.map { it.record })
        assertEquals(result.text, work.steps.last().detail)
        assertTrue(work.steps.last().isError)
        assertEquals("No events", (live.last() as TranscriptRow.MessageRow).text)
        val replay = projectTranscriptRows(listOf(prompt, narration, fold, call, result, answer), emptyList())
        assertEquals(3, replay.size)
        val folded = replay[1] as TranscriptRow.ToolGroupRow
        assertEquals(work.stableId, folded.stableId)
        assertEquals(work.stepCount, folded.stepCount)
        assertSame(fold, folded.steps.single().record)
        assertEquals(live.last(), replay.last())
        val huge = fold.copy(fold = fold.fold!!.copy(items = Int.MAX_VALUE))
        val one = projectTranscriptRows(listOf(huge, answer), emptyList()).first() as TranscriptRow.ToolGroupRow
        assertEquals(Int.MAX_VALUE, one.stepCount)
        assertEquals(1, one.steps.size)
    }

    @Test fun withdrawnWordsAndTheirPhotosStayHiddenAndDoNotReturnAsOptimisticRows() {
        val withdrawn = prompt.copy(withdrawn = true, clientMsgId = "local")
        val photo = Item("first#2", 10, role = "user", kind = "image", image = ImagePayload(mime = "image/png", lazy = true))
        val empty = Item("quiet", 11, kind = "thinking", text = " ")
        val capture = photo.copy(id = "snapshot", toolUseId = "call", seq = 12)
        val rows = projectTranscriptRows(
            listOf(withdrawn, photo, empty, call, capture),
            listOf(OptimisticMessage("local", "Check the agenda", OptimisticStatus.Delivered)),
        )
        val work = rows.single() as TranscriptRow.ToolGroupRow
        assertEquals(listOf(call, capture), work.steps.map { it.record })
    }

    @Test fun disclosureIsLocalToTheSessionHistoryHubAndWindow() {
        fun id(key: SessionKey = session, history: String = "a", gen: Long = 2L, detached: Boolean = false) =
            workDisclosureKey(gen, if (detached) SpatialDictationOwner.DetachedAgent else SpatialDictationOwner.Cockpit,
                key, history, "steps")
        val ids = listOf(id(), id(history = "b"), id(gen = 3), id(detached = true), id(SessionKey("desk", "other")),
            id(SessionKey("a/b", "c")), id(SessionKey("a", "b/c")))
        assertEquals(ids.size, ids.toSet().size)
    }

    @Test fun pagesRespectSourceLinePartsEvenWhenTheReplySharesTheLastLine() {
        val response = ItemsResponse(
            items = listOf(prompt, narration.copy(narration = null), call, call, result, answer),
            history = "edition",
        )
        val page = checkNotNull(request.resolve(response))
        assertEquals(listOf(narration.id, call.id, result.id), page.steps.map { it.id })
        assertNull(page.next)
        assertNull(request.resolve(response.copy(history = "different")))
        assertNull(request.resolve(response.copy(fallback = true)))
        assertNull(request.resolve(response.copy(items = listOf(fold))))
        assertNull(request.resolve(response.copy(items = listOf(result), more = true)))
        assertNull(request.resolve(response.copy(items = emptyList(), more = true)))
        assertNull(request.resolve(response.copy(items = listOf(call.copy(seq = 9)))))
        val withoutHistory = SpatialWorkRead.Range(fold, null)
        val next = checkNotNull(withoutHistory.resolve(response.copy(items = listOf(narration), more = true))?.next)
        assertEquals("edition", next.pageHistory)
        assertNull(next.resolve(response.copy(items = listOf(call), history = "different")))
    }

    @Test fun foldLoadsOnDemandAndContinuesFromTheLastCompleteLine() = runBlocking {
        val queries = mutableListOf<ItemsQuery>()
        val fixture = Fixture()
        fixture.transport.page = { key, query ->
            assertEquals(session, key)
            queries += query
            if (query.fromSeq == fold.seq) ItemsResponse(listOf(narration, call), history = "edition", more = true)
            else ItemsResponse(listOf(result, answer), history = "edition")
        }
        val original = fixture.state.value
        projectTranscriptRows(original.itemsBySession.getValue(session), emptyList())
        assertTrue(queries.isEmpty())
        val page = checkNotNull(fixture.read(request))
        assertEquals(listOf(ItemsQuery(fromSeq = 10, throughSeq = 12, history = "edition")), queries)
        val last = checkNotNull(fixture.read(checkNotNull(page.next)))
        assertEquals(ItemsQuery(fromSeq = 12, throughSeq = 12, history = "edition"), queries.last())
        assertEquals(result.text, last.steps.single().detail)
        assertNull(last.next)
        assertSame(original, fixture.state.value)
    }

    @Test fun failureIsRetryableAndAnUnrelatedFullItemCannotReplaceAResult() = runBlocking {
        val fixture = Fixture()
        val clipped = result.copy(text = "cut", fullSize = 480)
        val full = SpatialWorkRead.Full(fold, "edition", clipped)
        fixture.transport.full = { _, _ -> error("offline") }
        assertNull(fixture.read(full))
        fixture.transport.full = { _, _ -> answer }
        assertNull(fixture.read(full))
        fixture.transport.full = { _, _ -> clipped }
        assertNull(fixture.read(full))
        fixture.transport.full = { key, id ->
            assertEquals(session, key)
            assertEquals(result.id, id)
            result
        }
        assertEquals(result.text, fixture.read(full)?.steps?.single()?.detail)
        assertFalse(full.toString().contains("cut"))
    }

    @Test fun expiredOwnershipDropsSuspendedReads() = runBlocking {
        for (invalidate in listOf<(Fixture) -> Unit>(
            { it.runtime.lifecycleGen++ },
            { it.runtime.activeChatTransport = Transport() },
            { it.state.value = it.state.value.copy(itemsBySession = mapOf(session to listOf(answer))) },
            { it.state.value = it.state.value.copy(itemsLoadBySession = mapOf(session to SessionItemsLoadState(historyToken = "reset"))) },
        )) {
            val fixture = Fixture()
            val started = CompletableDeferred<Unit>()
            val resume = CompletableDeferred<Unit>()
            fixture.transport.page = { _, _ ->
                started.complete(Unit)
                resume.await()
                ItemsResponse(listOf(narration, call, result), history = "edition")
            }
            val suspended = async { fixture.read(request) }
            withTimeout(5_000L) { started.await() }
            synchronized(fixture.runtime.hubStorageLock) { invalidate(fixture) }
            resume.complete(Unit)
            assertNull(suspended.await())
        }
    }

    @Test fun largeBodiesRemainCompleteAcrossSurrogateBoundaries() {
        val original = "x".repeat(WORK_CHUNK - 1) + "\uD83D\uDE80" + "y".repeat(WORK_CHUNK)
        val chunks = (0..2).map { workTextChunk(original, it) }
        assertEquals(original, chunks.joinToString(""))
        assertTrue(chunks.none { it.first().isLowSurrogate() || it.last().isHighSurrogate() })
    }

    private inner class Fixture {
        val transport = Transport()
        val runtime = SpatialHubRuntime().apply {
            lifecycleGen = 3L
            activeChatTransport = transport
            activeHubScope = HubScope("hub", "edition")
        }
        val state = MutableStateFlow(SpatialUiState(
            itemsBySession = mapOf(session to listOf(prompt, fold, answer)),
            itemsLoadBySession = mapOf(session to SessionItemsLoadState(historyToken = "edition")),
        ))
        suspend fun read(request: SpatialWorkRead) = readSpatialWorkPage(runtime, state, session, request, 3L)
    }

    private class Transport : ChatTransport {
        var page: suspend (SessionKey, ItemsQuery) -> ItemsResponse = { _, _ -> error("Unexpected page") }
        var full: suspend (SessionKey, String) -> Item = { _, _ -> error("Unexpected item") }
        override suspend fun items(session: SessionKey, query: ItemsQuery) = page(session, query)
        override suspend fun fullItem(session: SessionKey, itemId: String) = full(session, itemId)
        override suspend fun image(session: SessionKey, itemId: String): ByteArray = error("Unexpected image")
        override suspend fun machines(): List<Machine> = emptyList()
        override suspend fun sessions(): List<Session> = emptyList()
        override suspend fun interactions(): List<Interaction> = emptyList()
        override suspend fun resolve(id: String, resolution: Resolution) = Unit
    }
}
