package persona.spacepro

import java.io.File
import java.time.Instant
import java.time.LocalDate
import java.time.ZoneOffset
import java.util.concurrent.CountDownLatch
import java.util.concurrent.TimeUnit
import java.util.concurrent.atomic.AtomicInteger
import java.util.concurrent.atomic.AtomicLong
import kotlinx.coroutines.CompletableDeferred
import kotlinx.coroutines.CoroutineScope
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.SupervisorJob
import kotlinx.coroutines.cancel
import kotlinx.coroutines.currentCoroutineContext
import kotlinx.coroutines.flow.MutableStateFlow
import kotlinx.coroutines.flow.first
import kotlinx.coroutines.runBlocking
import kotlinx.coroutines.withTimeout
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertNotNull
import org.junit.Assert.assertNull
import org.junit.Assert.assertTrue
import org.junit.Test
import persona.core.contracts.FeedItem
import persona.core.contracts.FeedResponse
import persona.core.contracts.TaskPlan
import persona.core.contracts.Todo
import persona.core.contracts.TodoAsk
import persona.core.contracts.TodoDecision
import persona.core.contracts.TodoDecisionBatchItem
import persona.core.contracts.TodoDecisionBatchResponse
import persona.core.contracts.TodoDecisionBatchResult
import persona.core.contracts.TodoDue
import persona.core.contracts.api.RequestManager
import persona.core.contracts.api.TaskWatchUnsupportedException
import persona.core.contracts.api.TasksApi
import persona.core.contracts.api.TodoHistoryCursor
import persona.core.contracts.api.TodoHistoryPage
import persona.core.contracts.generated.TodoDecisionOption
import persona.core.contracts.generated.TodoExecutionPermission
import persona.core.contracts.generated.TodoWait
import persona.core.contracts.generated.TodoWaitKind
import persona.core.contracts.generated.TodoWaitWatch
import persona.core.contracts.generated.TodoWaitWatchRisk
import persona.core.contracts.generated.TodoWaitWatchTrigger
import persona.core.demo.DemoHub
import persona.core.hub.HubError
import persona.core.hub.HubFailure
import persona.spacepro.state.HubParitySnapshot
import persona.spacepro.state.SpatialParityCoordinator
import persona.spacepro.state.SpatialTodoDetailEntry
import persona.spacepro.state.SpatialTodoNoticeKind
import persona.spacepro.state.SpatialTodosCoordinator
import persona.spacepro.state.SpatialTodosModel
import persona.spacepro.state.SpatialTodosWorkbenchState
import persona.spacepro.state.SpatialUiState

class SpaceProWave35DeepTodosTest {

    private fun awaitCondition(timeoutMs: Long = 3_000L, predicate: () -> Boolean) {
        val deadline = System.currentTimeMillis() + timeoutMs
        while (System.currentTimeMillis() < deadline) {
            if (predicate()) return
            Thread.sleep(10L)
        }
        assertTrue("Condition not met within ${timeoutMs}ms", predicate())
    }

    private class FakeTasksApi(
        var onPatchTodo: suspend (String, String?, String?, Boolean?) -> Todo = { id, t, n, _ ->
            Todo(id = id, title = t.orEmpty(), notes = n.orEmpty())
        },
        var onSetPriority: suspend (String, String) -> Todo = { id, p ->
            Todo(id = id, title = id, priority = p.ifEmpty { null })
        },
        var onSetDue: suspend (String, TodoDue) -> Todo = { id, due ->
            Todo(id = id, title = id).withDue(due)
        },
        var onClearDue: suspend (String) -> Todo = { id ->
            Todo(id = id, title = id).withoutDue()
        },
        var onSetSeen: suspend (String, Boolean) -> Todo = { id, seen ->
            Todo(id = id, title = id, doneAt = "2026-12-20T09:00:00Z", seenAt = if (seen) "2026-12-20T10:00:00Z" else null)
        },
        var onDelete: suspend (String) -> Unit = {},
        var onHistory: suspend (TodoHistoryCursor) -> TodoHistoryPage = { TodoHistoryPage(emptyList()) },
        var onDecisions: suspend (String) -> List<TodoDecision> = { emptyList() },
        var onAddDecision: suspend (String, String, String, String, String) -> TodoDecision = { id, q, c, r, s ->
            TodoDecision(id = "dec-new", todoId = id, question = q, choice = c, reason = r, supersedesId = s, source = "manual")
        },
        var onBatch: suspend (List<TodoDecisionBatchItem>) -> TodoDecisionBatchResponse = { items ->
            TodoDecisionBatchResponse(
                results = items.map { TodoDecisionBatchResult(todoId = it.todoId, ok = true, status = 200) },
                succeeded = items.size,
                failed = 0,
            )
        },
        var onCheckWatch: suspend (String, String) -> Unit = { _, _ -> },
        var onStopWatch: suspend (String, String) -> Unit = { _, _ -> },
        var onTodoDetail: suspend (String) -> Todo? = { null },
        var onTodoNeedsDetail: (Todo) -> Boolean = { false },
        var onTodoCacheVersion: (String) -> Long = { 0L },
        var onAnswerAsk: suspend (String, String, persona.core.contracts.api.AskAnswer) -> persona.core.contracts.api.TaskAnswerOutcome = { _, _, _ ->
            persona.core.contracts.api.TaskAnswerOutcome(delivery = persona.core.contracts.api.TaskAnswerDelivery.Delivered)
        },
        var onDismissPlan: suspend (String) -> TaskPlan = { id -> TaskPlan(id = id, state = "dismissed") },
        var onPatchTodoChecked: (suspend (String, String?, String?, Boolean?, Todo?) -> persona.core.contracts.api.TodoWriteOutcome)? = null,
        var onSetPriorityChecked: (suspend (String, String) -> persona.core.contracts.api.TodoWriteOutcome)? = null,
    ) : TasksApi {
        override suspend fun todos(): List<Todo> = emptyList()
        override suspend fun todo(id: String): Todo? = onTodoDetail(id)
        override fun todoNeedsDetail(todo: Todo): Boolean = onTodoNeedsDetail(todo)
        override fun todoCacheVersion(id: String): Long = onTodoCacheVersion(id)
        override suspend fun patchTodo(id: String, title: String?, notes: String?, done: Boolean?): Todo =
            onPatchTodo(id, title, notes, done)
        override suspend fun patchTodoChecked(
            id: String,
            title: String?,
            notes: String?,
            done: Boolean?,
            requireHydratedBaseline: Todo?,
        ): persona.core.contracts.api.TodoWriteOutcome =
            onPatchTodoChecked?.invoke(id, title, notes, done, requireHydratedBaseline)
                ?: super.patchTodoChecked(id, title, notes, done, requireHydratedBaseline)
        override suspend fun setTodoPriority(id: String, priority: String): Todo = onSetPriority(id, priority)
        override suspend fun setTodoPriorityChecked(id: String, priority: String): persona.core.contracts.api.TodoWriteOutcome =
            onSetPriorityChecked?.invoke(id, priority) ?: super.setTodoPriorityChecked(id, priority)
        override suspend fun setTodoDue(id: String, due: TodoDue): Todo = onSetDue(id, due)
        override suspend fun clearTodoDue(id: String): Todo = onClearDue(id)
        override suspend fun setTodoSeen(id: String, seen: Boolean): Todo = onSetSeen(id, seen)
        override suspend fun deleteTodo(id: String) = onDelete(id)
        override suspend fun todoHistory(cursor: TodoHistoryCursor): TodoHistoryPage = onHistory(cursor)
        override suspend fun todoDecisions(todoId: String): List<TodoDecision> = onDecisions(todoId)
        override suspend fun addTodoDecision(
            todoId: String,
            question: String,
            choice: String,
            reason: String,
            supersedesId: String,
        ): TodoDecision = onAddDecision(todoId, question, choice, reason, supersedesId)
        override suspend fun submitTodoDecisionsBatch(items: List<TodoDecisionBatchItem>): TodoDecisionBatchResponse =
            onBatch(items)
        override suspend fun checkTaskWatch(todoId: String, parkAt: String) = onCheckWatch(todoId, parkAt)
        override suspend fun stopTaskWatch(todoId: String, parkAt: String) = onStopWatch(todoId, parkAt)
        override suspend fun feed(conversation: String, since: String?): FeedResponse = FeedResponse()
        override suspend fun startPlan(id: String, remember: Boolean): TaskPlan = TaskPlan(id = id, state = "started")
        override suspend fun dismissPlan(id: String): TaskPlan = onDismissPlan(id)
        override suspend fun answerTaskWithOutcome(
            todoId: String,
            askedAt: String,
            answer: persona.core.contracts.api.AskAnswer,
        ): persona.core.contracts.api.TaskAnswerOutcome = onAnswerAsk(todoId, askedAt, answer)
        override suspend fun retryTask(todoId: String): Todo = Todo(id = todoId)
        override suspend fun removeTask(todoId: String) = Unit
        override suspend fun route(conversation: String, todoId: String, text: String): FeedItem = FeedItem(id = "f1")
        override suspend fun today(conversation: String): FeedItem = FeedItem(id = "f2")
        override suspend fun mainConversation(): String? = null
        override suspend fun inboxReply(itemId: String, text: String, card: String?) = Unit
    }

    @Test
    fun pureModelValidatesDatesPrioritiesWatchHistoryMergeAndBatchSafety() {
        assertEquals("high", SpatialTodosModel.normalizePriority(" HIGH "))
        assertEquals("low", SpatialTodosModel.normalizePriority("Low"))
        assertEquals("", SpatialTodosModel.normalizePriority("normal"))
        assertEquals("", SpatialTodosModel.normalizePriority(null))

        assertEquals(LocalDate.of(2028, 2, 29), SpatialTodosModel.parseIsoDateStrict("2028-02-29"))
        assertNull(SpatialTodosModel.parseIsoDateStrict("2026-02-31"))
        assertNull(SpatialTodosModel.parseIsoDateStrict("2026-13-01"))
        assertNull(SpatialTodosModel.parseIsoDateStrict("2026/12/20"))

        val primaryDone = listOf(Todo(id = "t1", title = "Fresh", doneAt = "2026-12-20T09:00:00Z"))
        val history = listOf(
            Todo(id = "t1", title = "Stale duplicate", doneAt = "2026-12-20T09:00:00Z"),
            Todo(id = "t2", title = "Older", doneAt = "2026-12-18T09:00:00Z"),
            Todo(id = "t3", title = "Still open"),
        )
        val merged = SpatialTodosModel.mergeDoneHistory(primaryDone, history)
        assertEquals(listOf("t1", "t2"), merged.map { it.id })
        assertEquals("Fresh", merged.first().title)

        // Batch safety: exclude blocked, irreversible, visible_to_others, executionPermission offers.
        val safeAsk = Todo(
            id = "safe",
            title = "Safe",
            ask = TodoAsk(
                outcome = "decide",
                askedAt = "2026-12-20T09:00:00Z",
                question = "Pick one",
                options = listOf(TodoDecisionOption(label = "Option A")),
            ),
        )
        val irreversibleAsk = safeAsk.copy(
            id = "irrev",
            ask = safeAsk.ask!!.copy(whyOwner = "irreversible"),
        )
        val visibleAsk = safeAsk.copy(
            id = "vis",
            ask = safeAsk.ask!!.copy(whyOwner = "visible_to_others"),
        )
        val blockedAsk = safeAsk.copy(
            id = "blk",
            ask = safeAsk.ask!!.copy(delivery = "blocked", chosen = "Option A"),
        )
        val execAsk = safeAsk.copy(
            id = "exec",
            ask = safeAsk.ask!!.copy(
                options = listOf(
                    TodoDecisionOption(
                        label = "Run shell",
                        executionPermission = TodoExecutionPermission(
                            mode = "full",
                            source = "policy",
                            revision = "r1",
                        ),
                    ),
                ),
            ),
        )
        val batchable = SpatialTodosModel.batchableDecisions(listOf(safeAsk, irreversibleAsk, visibleAsk, blockedAsk, execAsk))
        assertEquals(listOf("safe"), batchable.map { it.todoId })

        assertTrue(SpatialTodosModel.isJustFinished(Todo(id = "d1", doneAt = "2026-12-20T09:00:00Z", seenAt = null)))
        assertFalse(SpatialTodosModel.isJustFinished(Todo(id = "d2", doneAt = "2026-12-20T09:00:00Z", seenAt = "2026-12-20T09:30:00Z")))
        assertFalse(SpatialTodosModel.isJustFinished(Todo(id = "d3", doneAt = "2026-12-20T09:00:00Z", cancelledAt = "2026-12-20T09:00:00Z")))

        val activeWatch = TodoWaitWatch(
            parkAt = "2026-12-20T08:00:00Z",
            machine = "mac",
            command = "gh run watch",
            intervalS = 60,
            timeoutS = 30,
            trigger = TodoWaitWatchTrigger.ExitCode,
            exitCode = 0,
            risk = TodoWaitWatchRisk.Low,
        )
        val watchingTodo = Todo(id = "w1", wait = TodoWait(kind = TodoWaitKind.ExternalEvent, watch = activeWatch))
        assertNotNull(SpatialTodosModel.activeWatch(watchingTodo))
        assertNull(SpatialTodosModel.activeWatch(watchingTodo.copy(wait = watchingTodo.wait!!.copy(watch = activeWatch.copy(stopped = true)))))
        assertNull(SpatialTodosModel.activeWatch(watchingTodo.copy(doneAt = "2026-12-20T10:00:00Z")))

        val redacted = SpatialTodosModel.redactError(IllegalStateException("Bearer secret-todo-token-999"), "en")
        assertFalse(redacted.contains("secret-todo-token-999"))
    }

    @Test
    fun sparseEditsPreserveOmittedFieldsAndSendExplicitClears() = runBlocking {
        val summary = Todo("task", title = "Pack")
        val state = MutableStateFlow(SpatialUiState(hubParity = HubParitySnapshot(todos = listOf(summary))))
        var server = summary.copy(notes = "Bring keys")
        val patches = mutableListOf<Pair<String?, String?>>()
        val api = FakeTasksApi(onPatchTodo = { id, title, notes, done ->
            check(id == server.id && done == null)
            patches += title to notes
            server = server.copy(title = title ?: server.title, notes = notes ?: server.notes)
            server
        })
        val coordinator = SpatialTodosCoordinator(
            hubStorageLock = Any(), state = state, defaultScope = this, currentGenLocked = { 1L },
            activeScopeLocked = { null }, activeLiveConnectionLocked = { null },
            activeDemoHubLocked = { null }, activeTasksApiLocked = { api },
        )
        suspend fun save(title: String?, notes: String?): Todo {
            coordinator.updateTodoDetails(summary.id, title, notes, expectedHubGen = 1L)
            return withTimeout(3_000) {
                state.first { it.todosWorkbench.mutatingTodoIds.isEmpty() }.hubParity.todos.single()
            }
        }
        assertEquals("Bring keys", save(" Pack a bag ", null).notes)
        server = server.copy(title = "Pack for Friday")
        assertEquals("Pack for Friday", save(null, "Bring a map  ").title)
        assertEquals("", save(null, "").notes)
        assertEquals(listOf("Pack a bag" to null, null to "Bring a map", null to ""), patches)
        assertEquals(3L, state.value.todosWorkbench.editSaveEpoch)
    }

    @Test
    fun liveCoordinatorCoversEditsDuePreservationDeleteHistoryDecisionsBatchAndWatchControls() {
        val lock = Any()
        val hubGen = AtomicLong(1L)
        val fixedNow = Instant.parse("2026-12-20T10:00:00Z")
        val watch = TodoWaitWatch(
            parkAt = "2026-12-20T08:30:00Z",
            machine = "mac-studio",
            command = "gh run watch",
            intervalS = 120,
            timeoutS = 60,
            trigger = TodoWaitWatchTrigger.ExitCode,
            exitCode = 0,
            risk = TodoWaitWatchRisk.Low,
        )
        val todo1 = Todo(
            id = "t-1",
            title = "Initial title",
            notes = "Initial notes",
            dueAt = "2026-12-20T14:30:00Z", // Timed due_at — moving day MUST preserve 14:30 UTC!
            priority = "high",
            ask = TodoAsk(
                outcome = "decide",
                askedAt = "2026-12-20T09:00:00Z",
                question = "Merge PR?",
                options = listOf(TodoDecisionOption(label = "Merge"), TodoDecisionOption(label = "Wait")),
            ),
            wait = TodoWait(kind = TodoWaitKind.ExternalEvent, watch = watch),
        )
        val todo2 = Todo(
            id = "t-2",
            title = "Beta release",
            ask = TodoAsk(
                outcome = "decide",
                askedAt = "2026-12-20T09:05:00Z",
                question = "Cut beta?",
                options = listOf(TodoDecisionOption(label = "Ship"), TodoDecisionOption(label = "Hold")),
            ),
        )
        val doneTodo = Todo(id = "t-done", title = "Just finished", doneAt = "2026-12-20T09:45:00Z")

        val state = MutableStateFlow(
            SpatialUiState(
                hubParity = HubParitySnapshot(
                    todos = listOf(todo1, todo2, doneTodo),
                    todoClosedCursors = listOf(TodoHistoryCursor(manager = null, cursor = "cur-1")),
                ),
            ),
        )
        val scope = CoroutineScope(SupervisorJob() + Dispatchers.IO)

        val capturedDues = mutableListOf<TodoDue>()
        val capturedBatch = mutableListOf<List<TodoDecisionBatchItem>>()
        val capturedWatchChecks = mutableListOf<Pair<String, String>>()
        val capturedWatchStops = mutableListOf<Pair<String, String>>()
        val deletedIds = mutableListOf<String>()
        val changedCount = AtomicInteger(0)

        var failHistoryOnce = true
        var watchUnsupported = false
        var gateDecisionsRead = false
        val decReadStarted = CountDownLatch(1)
        val decReadRelease = CompletableDeferred<Unit>()

        val fakeApi = FakeTasksApi(
            onPatchTodo = { id, title, notes, _ ->
                todo1.copy(id = id, title = title ?: todo1.title, notes = notes ?: todo1.notes)
            },
            onSetPriority = { id, p -> todo1.copy(id = id, priority = p.ifEmpty { null }) },
            onSetDue = { id, due ->
                synchronized(capturedDues) { capturedDues += due }
                todo1.copy(id = id).withDue(due)
            },
            onClearDue = { id -> todo1.copy(id = id).withoutDue() },
            onSetSeen = { id, seen ->
                doneTodo.copy(id = id, seenAt = if (seen) fixedNow.toString() else null)
            },
            onDelete = { id -> synchronized(deletedIds) { deletedIds += id } },
            onHistory = { cursor ->
                if (failHistoryOnce) {
                    failHistoryOnce = false
                    throw IllegalStateException("Bearer leak-token history failed")
                }
                if (cursor.cursor == "cur-1") {
                    TodoHistoryPage(
                        todos = listOf(
                            doneTodo, // duplicate of primary — must be deduplicated
                            Todo(id = "t-hist-1", title = "Hist 1", doneAt = "2026-12-19T10:00:00Z"),
                        ),
                        nextCursor = "cur-2",
                    )
                } else {
                    TodoHistoryPage(
                        todos = listOf(Todo(id = "t-hist-2", title = "Hist 2", doneAt = "2026-12-18T10:00:00Z")),
                        nextCursor = null,
                    )
                }
            },
            onDecisions = { id ->
                if (id == "t-2") throw HubFailure(HubError.Protocol, status = 404)
                if (gateDecisionsRead) {
                    decReadStarted.countDown()
                    decReadRelease.await()
                }
                listOf(
                    TodoDecision(id = "d-1", todoId = id, question = "Q1", choice = "C1", source = "manual"),
                )
            },
            onAddDecision = { id, q, c, r, sup ->
                TodoDecision(id = "d-2", todoId = id, question = q, choice = c, reason = r, supersedesId = sup, source = "manual")
            },
            onBatch = { items ->
                synchronized(capturedBatch) { capturedBatch += items }
                TodoDecisionBatchResponse(
                    results = listOf(
                        TodoDecisionBatchResult(todoId = "t-1", ok = true, status = 200),
                        TodoDecisionBatchResult(todoId = "t-2", ok = false, status = 409, error = "Bearer tok-xyz stale round"),
                    ),
                    succeeded = 1,
                    failed = 1,
                )
            },
            onCheckWatch = { id, parkAt ->
                if (watchUnsupported) throw TaskWatchUnsupportedException()
                synchronized(capturedWatchChecks) { capturedWatchChecks += (id to parkAt) }
            },
            onStopWatch = { id, parkAt ->
                synchronized(capturedWatchStops) { capturedWatchStops += (id to parkAt) }
            },
        )

        val coordinator = SpatialTodosCoordinator(
            hubStorageLock = lock,
            state = state,
            defaultScope = scope,
            currentGenLocked = { hubGen.get() },
            activeScopeLocked = { scope },
            activeLiveConnectionLocked = { null },
            activeDemoHubLocked = { null },
            activeTasksApiLocked = { null },
            onTodosChanged = { changedCount.incrementAndGet() },
            apiProvider = { fakeApi },
            nowProvider = { fixedNow },
            zoneProvider = { ZoneOffset.UTC },
        )

        try {
            // 1. Inline edit title/notes + priority + timed due-date preservation + clear due + seen toggle.
            coordinator.updateTodoDetails("t-1", "Updated title", "Updated notes", expectedHubGen = 1L)
            awaitCondition { "t-1" !in state.value.todosWorkbench.mutatingTodoIds && state.value.todosWorkbench.editSaveEpoch == 1L }
            assertEquals("Updated title", state.value.hubParity.todos.first { it.id == "t-1" }.title)

            coordinator.setTodoPriority("t-1", "low", expectedHubGen = 1L)
            awaitCondition { "t-1" !in state.value.todosWorkbench.mutatingTodoIds && state.value.hubParity.todos.first { it.id == "t-1" }.priority == "low" }

            coordinator.setTodoDueDay("t-1", LocalDate.of(2026, 12, 22), expectedHubGen = 1L)
            awaitCondition { "t-1" !in state.value.todosWorkbench.mutatingTodoIds && capturedDues.isNotEmpty() }
            assertEquals(TodoDue.At(Instant.parse("2026-12-22T14:30:00Z")), capturedDues.single())

            coordinator.clearTodoDue("t-1", expectedHubGen = 1L)
            awaitCondition { "t-1" !in state.value.todosWorkbench.mutatingTodoIds && state.value.hubParity.todos.first { it.id == "t-1" }.due == null }

            coordinator.setTodoSeen("t-done", true, expectedHubGen = 1L)
            awaitCondition { "t-done" !in state.value.todosWorkbench.mutatingTodoIds && state.value.hubParity.todos.first { it.id == "t-done" }.seenAt != null }

            // 2. Done history paging: failure preserves cursor + redacts error; retry loads 2 pages & deduplicates!
            coordinator.loadMoreDoneHistory(expectedHubGen = 1L)
            awaitCondition { !state.value.todosWorkbench.historyLoading && state.value.todosWorkbench.historyError != null }
            assertFalse(state.value.todosWorkbench.historyError!!.contains("leak-token"))
            assertEquals(
                "cur-1",
                SpatialTodosModel.effectiveClosedCursors(
                    state.value.hubParity.todoClosedCursors,
                    state.value.todosWorkbench.historyCursorProgress,
                ).single().cursor,
            )

            coordinator.loadMoreDoneHistory(expectedHubGen = 1L)
            awaitCondition { !state.value.todosWorkbench.historyLoading && state.value.todosWorkbench.historyTodos.size == 1 }
            assertEquals(
                "cur-2",
                SpatialTodosModel.effectiveClosedCursors(
                    state.value.hubParity.todoClosedCursors,
                    state.value.todosWorkbench.historyCursorProgress,
                ).single().cursor,
            )

            coordinator.loadMoreDoneHistory(expectedHubGen = 1L)
            awaitCondition { !state.value.todosWorkbench.historyLoading && state.value.todosWorkbench.historyTodos.size == 2 }
            assertTrue(
                SpatialTodosModel.effectiveClosedCursors(
                    state.value.hubParity.todoClosedCursors,
                    state.value.todosWorkbench.historyCursorProgress,
                ).isEmpty(),
            )

            // 3. Decisions: 404 sets supported=false; write cancels gated read without stranding loading=true & marks supersededBy!
            coordinator.loadTodoDecisions("t-2", expectedHubGen = 1L)
            awaitCondition { state.value.todosWorkbench.decisionsByTodoId["t-2"]?.loaded == true }
            assertFalse(state.value.todosWorkbench.decisionsByTodoId["t-2"]!!.supported)

            coordinator.loadTodoDecisions("t-1", expectedHubGen = 1L)
            awaitCondition { state.value.todosWorkbench.decisionsByTodoId["t-1"]?.loaded == true }
            assertEquals("d-1", state.value.todosWorkbench.decisionsByTodoId["t-1"]!!.items.single().id)

            gateDecisionsRead = true
            coordinator.loadTodoDecisions("t-1", force = true, expectedHubGen = 1L)
            assertTrue(decReadStarted.await(2, TimeUnit.SECONDS))
            assertTrue(state.value.todosWorkbench.decisionsByTodoId["t-1"]!!.loading)
            coordinator.addTodoDecision("t-1", "Q1", "C2", "Better reason", supersedesId = "d-1", expectedHubGen = 1L)
            assertFalse("Write cancelling read must clear loading immediately", state.value.todosWorkbench.decisionsByTodoId["t-1"]!!.loading)
            awaitCondition { state.value.todosWorkbench.decisionsByTodoId["t-1"]?.adding == false && state.value.todosWorkbench.decisionsByTodoId["t-1"]!!.items.size == 2 }
            assertEquals("d-2", state.value.todosWorkbench.decisionsByTodoId["t-1"]!!.items.first().supersededBy)
            gateDecisionsRead = false

            // 4. Batch pending decisions: sends expectedAskId/expectedAskedAt, clears ONLY succeeded draft, redacts 409 error!
            val candidates = SpatialTodosModel.batchableDecisions(state.value.hubParity.todos)
            assertEquals(2, candidates.size)
            val c1 = candidates.first { it.todoId == "t-1" }
            val c2 = candidates.first { it.todoId == "t-2" }
            coordinator.stageBatchDecisionOption(c1.roundKey, "Merge", expectedHubGen = 1L)
            coordinator.stageBatchDecisionReply(c2.roundKey, "Ship next week", expectedHubGen = 1L)
            coordinator.submitStagedBatchDecisions(expectedHubGen = 1L)
            awaitCondition { !state.value.todosWorkbench.submittingBatch && state.value.todosWorkbench.batchResultsByRoundKey.isNotEmpty() }
            assertEquals(SpatialTodoNoticeKind.BatchPartial, state.value.todosWorkbench.feedback?.noticeKind)
            assertNull("Succeeded round draft must be cleared", state.value.todosWorkbench.batchDraftsByRoundKey[c1.roundKey])
            assertNotNull("Failed 409 round draft must be preserved", state.value.todosWorkbench.batchDraftsByRoundKey[c2.roundKey])
            assertNull("Succeeded round must not retain error entry", state.value.todosWorkbench.batchResultsByRoundKey[c1.roundKey])
            assertFalse(state.value.todosWorkbench.batchResultsByRoundKey[c2.roundKey]!!.error.orEmpty().contains("tok-xyz"))
            val sent = capturedBatch.single()
            assertEquals("Merge", sent.first { it.todoId == "t-1" }.option)
            assertEquals(c1.askedAt, sent.first { it.todoId == "t-1" }.expectedAskedAt)
            assertEquals("Ship next week", sent.first { it.todoId == "t-2" }.reply)
            assertTrue(changedCount.get() >= 1)

            // 5. Watch controls: mismatched parkAt ignored; matching parkAt echoed verbatim; unsupported maps cleanly.
            coordinator.checkTaskWatch("t-1", "wrong-park-at", expectedHubGen = 1L)
            assertTrue(capturedWatchChecks.isEmpty())
            coordinator.checkTaskWatch("t-1", watch.parkAt, expectedHubGen = 1L)
            awaitCondition { "t-1" !in state.value.todosWorkbench.mutatingTodoIds && capturedWatchChecks.size == 1 }
            assertEquals("t-1" to watch.parkAt, capturedWatchChecks.single())

            watchUnsupported = true
            coordinator.checkTaskWatch("t-1", watch.parkAt, expectedHubGen = 1L)
            awaitCondition { "t-1" !in state.value.todosWorkbench.mutatingTodoIds && state.value.todosWorkbench.feedback?.noticeKind == SpatialTodoNoticeKind.Unsupported }

            coordinator.stopTaskWatch("t-1", watch.parkAt, expectedHubGen = 1L)
            awaitCondition { "t-1" !in state.value.todosWorkbench.mutatingTodoIds && capturedWatchStops.size == 1 }
            assertEquals("t-1" to watch.parkAt, capturedWatchStops.single())

            // 6. Delete removes from primary + clears decisions entry.
            coordinator.deleteTodo("t-1", expectedHubGen = 1L)
            awaitCondition { "t-1" !in state.value.todosWorkbench.mutatingTodoIds && state.value.hubParity.todos.none { it.id == "t-1" } }
            assertEquals(listOf("t-1"), deletedIds)
            assertNull(state.value.todosWorkbench.decisionsByTodoId["t-1"])
        } finally {
            decReadRelease.complete(Unit)
            synchronized(lock) { coordinator.clearLocked() }
            scope.cancel()
        }
    }

    @Test
    fun demoModeSupportsFullDeepTodosEditingHistoryDecisionsBatchAndWatchFlows() {
        val lock = Any()
        val fixedNow = Instant.parse("2026-12-20T10:00:00Z")
        val demoWatch = TodoWaitWatch(
            parkAt = "2026-12-20T09:00:00Z",
            machine = "mac-studio",
            command = "gh run watch",
            intervalS = 300,
            timeoutS = 60,
            trigger = TodoWaitWatchTrigger.ExitCode,
            exitCode = 0,
            risk = TodoWaitWatchRisk.Low,
        )
        val demoTodos = listOf(
            Todo(
                id = "demo-todo-1",
                title = "Review PR",
                priority = "high",
                ask = TodoAsk(
                    outcome = "decide",
                    askedAt = "2026-12-20T09:10:00Z",
                    question = "Approve?",
                    options = listOf(TodoDecisionOption(label = "Approve")),
                ),
            ),
            Todo(
                id = "demo-todo-4",
                title = "Watch CI",
                wait = TodoWait(kind = TodoWaitKind.ExternalEvent, watch = demoWatch),
            ),
            Todo(id = "demo-todo-3", title = "Ship notes", doneAt = "2026-12-19T10:00:00Z"),
        )
        val state = MutableStateFlow(
            SpatialUiState(
                hubParity = HubParitySnapshot(
                    todos = demoTodos,
                    todoClosedCursors = listOf(TodoHistoryCursor(null, "demo-page-1")),
                ),
            ),
        )
        val scope = CoroutineScope(SupervisorJob() + Dispatchers.IO)
        val demoJson = listOf(
            File("../core/demo/src/main/assets/demo/Demo.en.json"),
            File("android/core/demo/src/main/assets/demo/Demo.en.json"),
        ).first { it.isFile }.readText()
        val demoHub = DemoHub(demoJson, scope)

        val coordinator = SpatialTodosCoordinator(
            hubStorageLock = lock,
            state = state,
            defaultScope = scope,
            currentGenLocked = { 1L },
            activeScopeLocked = { scope },
            activeLiveConnectionLocked = { null },
            activeDemoHubLocked = { demoHub },
            activeTasksApiLocked = { null },
            nowProvider = { fixedNow },
            zoneProvider = { ZoneOffset.UTC },
        )

        try {
            coordinator.updateTodoDetails("demo-todo-1", "Review PR #42", "Looks clean")
            assertEquals("Review PR #42", state.value.hubParity.todos.first { it.id == "demo-todo-1" }.title)
            coordinator.updateTodoDetails("demo-todo-1", "Review again", null)
            assertEquals("Looks clean", state.value.hubParity.todos.first { it.id == "demo-todo-1" }.notes)
            coordinator.updateTodoDetails("demo-todo-1", null, "")
            val saved = state.value
            val edited = saved.hubParity.todos.first { it.id == "demo-todo-1" }
            assertEquals("Review again", edited.title)
            assertEquals("", edited.notes)
            coordinator.updateTodoDetails(edited.id, null, null)
            coordinator.updateTodoDetails(edited.id, " ", "Invalid")
            coordinator.updateTodoDetails(edited.id, null, "Stale", expectedHubGen = 0L)
            assertEquals(saved, state.value)

            coordinator.setTodoPriority("demo-todo-1", "low")
            assertEquals("low", state.value.hubParity.todos.first { it.id == "demo-todo-1" }.priority)

            coordinator.setTodoDueDay("demo-todo-1", LocalDate.of(2026, 12, 25))
            assertEquals("2026-12-25", state.value.hubParity.todos.first { it.id == "demo-todo-1" }.dueDate)
            coordinator.clearTodoDue("demo-todo-1")
            assertNull(state.value.hubParity.todos.first { it.id == "demo-todo-1" }.due)

            coordinator.setTodoSeen("demo-todo-3", true)
            assertNotNull(state.value.hubParity.todos.first { it.id == "demo-todo-3" }.seenAt)

            coordinator.loadMoreDoneHistory()
            assertEquals(2, state.value.todosWorkbench.historyTodos.size)
            assertTrue(
                SpatialTodosModel.effectiveClosedCursors(
                    state.value.hubParity.todoClosedCursors,
                    state.value.todosWorkbench.historyCursorProgress,
                ).isEmpty(),
            )

            coordinator.loadTodoDecisions("demo-todo-1")
            assertEquals(1, state.value.todosWorkbench.decisionsByTodoId["demo-todo-1"]!!.items.size)
            coordinator.addTodoDecision("demo-todo-1", "Rollout?", "Canary first", supersedesId = "demo-dec-1")
            val decs = state.value.todosWorkbench.decisionsByTodoId["demo-todo-1"]!!.items
            assertEquals(2, decs.size)
            assertFalse(decs.first().isCurrent)

            val candidate = SpatialTodosModel.batchableDecisions(state.value.hubParity.todos).single()
            coordinator.stageBatchDecisionOption(candidate.roundKey, "Approve")
            coordinator.submitStagedBatchDecisions()
            assertNull(state.value.hubParity.todos.first { it.id == "demo-todo-1" }.ask)

            coordinator.checkTaskWatch("demo-todo-4", demoWatch.parkAt)
            assertEquals(fixedNow.toString(), state.value.hubParity.todos.first { it.id == "demo-todo-4" }.wait?.watch?.observation?.checkedAt)
            coordinator.stopTaskWatch("demo-todo-4", demoWatch.parkAt)
            assertEquals(true, state.value.hubParity.todos.first { it.id == "demo-todo-4" }.wait?.watch?.stopped)

            coordinator.deleteTodo("demo-todo-3")
            assertTrue(state.value.hubParity.todos.none { it.id == "demo-todo-3" })
        } finally {
            synchronized(lock) { coordinator.clearLocked() }
            scope.cancel()
        }
    }

    @Test
    fun wave35StringsMaintainStrictTrilingualParityAndBranding() {
        val resRoot = listOf(
            File("src/main/res"),
            File("android/spacepro/src/main/res"),
        ).first { it.isDirectory }
        val en = File(resRoot, "values/strings.xml").readText()
        val zh = File(resRoot, "values-zh/strings.xml").readText()
        val ja = File(resRoot, "values-ja/strings.xml").readText()

        val keyRegex = Regex("""name="(spacepro_(?:todo|demo_todo)_[a-z0-9_]+)"""")
        val enKeys = keyRegex.findAll(en).map { it.groupValues[1] }.toSet()
        val zhKeys = keyRegex.findAll(zh).map { it.groupValues[1] }.toSet()
        val jaKeys = keyRegex.findAll(ja).map { it.groupValues[1] }.toSet()
        assertTrue("Expected Wave 35 todo strings to be defined", enKeys.size >= 75)
        assertEquals("zh must match en Wave 35 keys exactly", enKeys, zhKeys)
        assertEquals("ja must match en Wave 35 keys exactly", enKeys, jaKeys)

        // Strict Persona server branding & Japanese ToDo terminology parity across all 3 locales.
        assertTrue(en.contains("To-do updated on the Persona server."))
        assertTrue(zh.contains("已在 Persona 服务器更新该待办。"))
        assertTrue(ja.contains("Persona サーバー上の ToDo を更新しました。"))
        assertTrue(en.contains("Delete this to-do permanently from the Persona server?"))
        assertTrue(zh.contains("确定从 Persona 服务器永久删除此待办吗？"))
        assertTrue(ja.contains("この ToDo を Persona サーバーから完全に削除しますか？"))
    }

    @Test
    fun historyCursorProgressSurvivesParityRefreshesAndMultiManagerShifts() {
        val lock = Any()
        val scope = CoroutineScope(SupervisorJob() + Dispatchers.IO)
        val initialCursors = listOf(
            TodoHistoryCursor("mgr-a", "a-1"),
            TodoHistoryCursor("mgr-b", "b-1"),
        )
        val state = MutableStateFlow(
            SpatialUiState(
                hubParity = HubParitySnapshot(
                    todos = listOf(Todo(id = "primary-done", title = "Primary", doneAt = "2026-12-20T09:00:00Z")),
                    todoClosedCursors = initialCursors,
                ),
            ),
        )
        val requestedCursors = mutableListOf<TodoHistoryCursor>()
        val fakeApi = FakeTasksApi(
            onHistory = { cursor ->
                synchronized(requestedCursors) { requestedCursors += cursor }
                when (cursor) {
                    TodoHistoryCursor("mgr-a", "a-1") -> {
                        // Simulate a concurrent parity refresh that removes mgr-a from the head while mgr-a is in flight.
                        state.value = state.value.copy(
                            hubParity = state.value.hubParity.copy(
                                todoClosedCursors = listOf(
                                    TodoHistoryCursor("mgr-b", "b-1"),
                                    TodoHistoryCursor("mgr-a", "a-1"),
                                ),
                            ),
                        )
                        TodoHistoryPage(
                            todos = listOf(Todo(id = "hist-a1", title = "A1", doneAt = "2026-12-19T10:00:00Z")),
                            nextCursor = "a-2",
                        )
                    }
                    TodoHistoryCursor("mgr-b", "b-1") -> TodoHistoryPage(
                        // Duplicate only — must emit HistoryUpToDate instead of silently leaving feedback unchanged.
                        todos = listOf(Todo(id = "primary-done", title = "Primary", doneAt = "2026-12-20T09:00:00Z")),
                        nextCursor = null,
                    )
                    TodoHistoryCursor("mgr-a", "a-2") -> TodoHistoryPage(
                        todos = listOf(Todo(id = "hist-a2", title = "A2", doneAt = "2026-12-18T10:00:00Z")),
                        nextCursor = null,
                    )
                    else -> TodoHistoryPage(emptyList(), nextCursor = null)
                }
            },
        )
        val coordinator = SpatialTodosCoordinator(
            hubStorageLock = lock,
            state = state,
            defaultScope = scope,
            currentGenLocked = { 1L },
            activeScopeLocked = { scope },
            activeLiveConnectionLocked = { null },
            activeDemoHubLocked = { null },
            activeTasksApiLocked = { null },
            apiProvider = { fakeApi },
        )
        try {
            // Page 1 consumes mgr-a/a-1 -> advances mgr-a to a-2 WITHOUT dropping mgr-b/b-1!
            coordinator.loadMoreDoneHistory(expectedHubGen = 1L)
            awaitCondition { !state.value.todosWorkbench.historyLoading && state.value.todosWorkbench.historyTodos.size == 1 }
            // Simulate a full stateless server parity refresh resetting todoClosedCursors back to initialCursors.
            state.value = state.value.copy(hubParity = state.value.hubParity.copy(todoClosedCursors = initialCursors))
            val effectiveAfterRefresh = SpatialTodosModel.effectiveClosedCursors(
                state.value.hubParity.todoClosedCursors,
                state.value.todosWorkbench.historyCursorProgress,
            )
            assertEquals(
                listOf(TodoHistoryCursor("mgr-a", "a-2"), TodoHistoryCursor("mgr-b", "b-1")),
                effectiveAfterRefresh,
            )

            // Next tap fetches mgr-a/a-2 (NOT mgr-a/a-1 again!).
            coordinator.loadMoreDoneHistory(expectedHubGen = 1L)
            awaitCondition { !state.value.todosWorkbench.historyLoading && state.value.todosWorkbench.historyTodos.size == 2 }
            assertEquals(
                listOf(TodoHistoryCursor("mgr-b", "b-1")),
                SpatialTodosModel.effectiveClosedCursors(
                    state.value.hubParity.todoClosedCursors,
                    state.value.todosWorkbench.historyCursorProgress,
                ),
            )

            // Final tap fetches mgr-b/b-1 which returns only duplicates -> surfaces HistoryUpToDate feedback!
            coordinator.loadMoreDoneHistory(expectedHubGen = 1L)
            awaitCondition { !state.value.todosWorkbench.historyLoading && state.value.todosWorkbench.feedback?.noticeKind == SpatialTodoNoticeKind.HistoryUpToDate }
            assertEquals(
                listOf(
                    TodoHistoryCursor("mgr-a", "a-1"),
                    TodoHistoryCursor("mgr-a", "a-2"),
                    TodoHistoryCursor("mgr-b", "b-1"),
                ),
                requestedCursors,
            )
            assertTrue(
                SpatialTodosModel.effectiveClosedCursors(
                    state.value.hubParity.todoClosedCursors,
                    state.value.todosWorkbench.historyCursorProgress,
                ).isEmpty(),
            )
        } finally {
            synchronized(lock) { coordinator.clearLocked() }
            scope.cancel()
        }
    }

    @Test
    fun addingDecisionDuringFirstInFlightReadRehydratesFullServerLog() {
        val lock = Any()
        val scope = CoroutineScope(SupervisorJob() + Dispatchers.IO)
        val state = MutableStateFlow(
            SpatialUiState(
                hubParity = HubParitySnapshot(todos = listOf(Todo(id = "t-1", title = "Task 1"))),
            ),
        )
        val firstReadStarted = CountDownLatch(1)
        val firstReadGate = CompletableDeferred<Unit>()
        val readCalls = AtomicInteger(0)
        val serverDecisions = mutableListOf(
            TodoDecision(id = "d-old", todoId = "t-1", question = "Old Q", choice = "Old C", source = "manual"),
        )
        val fakeApi = FakeTasksApi(
            onDecisions = { _ ->
                if (readCalls.incrementAndGet() == 1) {
                    firstReadStarted.countDown()
                    firstReadGate.await()
                }
                synchronized(serverDecisions) { serverDecisions.toList() }
            },
            onAddDecision = { id, q, c, r, sup ->
                val created = TodoDecision(
                    id = "d-new",
                    todoId = id,
                    question = q,
                    choice = c,
                    reason = r,
                    supersedesId = sup,
                    source = "manual",
                )
                synchronized(serverDecisions) { serverDecisions += created }
                created
            },
        )
        val coordinator = SpatialTodosCoordinator(
            hubStorageLock = lock,
            state = state,
            defaultScope = scope,
            currentGenLocked = { 1L },
            activeScopeLocked = { scope },
            activeLiveConnectionLocked = { null },
            activeDemoHubLocked = { null },
            activeTasksApiLocked = { null },
            apiProvider = { fakeApi },
        )
        try {
            coordinator.loadTodoDecisions("t-1", expectedHubGen = 1L)
            assertTrue(firstReadStarted.await(2, TimeUnit.SECONDS))
            assertFalse(state.value.todosWorkbench.decisionsByTodoId["t-1"]!!.loaded)

            // Save a new decision BEFORE the initial read finishes: must re-hydrate instead of truncating to [d-new].
            coordinator.addTodoDecision("t-1", "New Q", "New C", expectedHubGen = 1L)
            awaitCondition {
                val entry = state.value.todosWorkbench.decisionsByTodoId["t-1"]
                entry != null && !entry.adding && !entry.loading && entry.loaded && entry.items.size == 2
            }
            val ids = state.value.todosWorkbench.decisionsByTodoId["t-1"]!!.items.map { it.id }
            assertEquals(listOf("d-old", "d-new"), ids)
            assertTrue("Expected re-hydration read after preempted first load", readCalls.get() >= 2)
        } finally {
            firstReadGate.complete(Unit)
            synchronized(lock) { coordinator.clearLocked() }
            scope.cancel()
        }
    }

    @Test
    fun reopeningPagedInHistoryTodoRehomesItAndRollsBackOnFailure() {
        val lock = Any()
        val scope = CoroutineScope(SupervisorJob() + Dispatchers.IO)
        val histTodo = Todo(id = "t-hist-1", title = "Older done", doneAt = "2026-12-18T10:00:00Z")
        val primaryTodo = Todo(id = "t-open", title = "Open")
        val state = MutableStateFlow(
            SpatialUiState(
                hubParity = HubParitySnapshot(todos = listOf(primaryTodo)),
                todosWorkbench = SpatialTodosWorkbenchState(historyTodos = listOf(histTodo)),
            ),
        )
        var failNextPatch = true
        val patchedCalls = mutableListOf<Pair<String, Boolean?>>()
        val fakeApi = FakeTasksApi(
            onPatchTodo = { id, _, _, done ->
                synchronized(patchedCalls) { patchedCalls += (id to done) }
                if (failNextPatch) {
                    failNextPatch = false
                    throw IllegalStateException("transient 500")
                }
                histTodo.copy(doneAt = if (done == true) "2026-12-20T10:00:00Z" else null, reopenedAt = "2026-12-20T10:00:00Z")
            },
        )
        val parity = SpatialParityCoordinator(
            hubStorageLock = lock,
            state = state,
            defaultScope = scope,
            currentGenLocked = { 1L },
            activeScopeLocked = { scope },
            activeLiveConnectionLocked = { null },
            activeDemoHubLocked = { null },
            activeChatTransportLocked = { null },
            activeInboxTransportLocked = { null },
            activeTasksApiLocked = { fakeApi },
            activeExtensionManagementLocked = { null },
            activeTokenLocked = { null },
            activeHubUrlLocked = { null },
            isCurrentHubGen = { it == 1L },
            isCurrentLiveConnection = { _, _ -> true },
            onSelectAssistantSession = { _, _, _ -> },
        )
        try {
            // 1. Failed reopen rolls back cleanly into historyTodos and removes from primary.
            parity.setTodoDone("t-hist-1", done = false)
            awaitCondition { "t-hist-1" !in state.value.mutatingTodoIds && state.value.bannerNotice != null }
            assertTrue(state.value.hubParity.todos.none { it.id == "t-hist-1" })
            assertEquals(listOf("t-hist-1"), state.value.todosWorkbench.historyTodos.map { it.id })

            // 2. Successful reopen removes from historyTodos and re-homes open row in hubParity.todos.
            parity.setTodoDone("t-hist-1", done = false)
            awaitCondition { "t-hist-1" !in state.value.mutatingTodoIds && state.value.hubParity.todos.any { it.id == "t-hist-1" } }
            assertFalse(state.value.hubParity.todos.first { it.id == "t-hist-1" }.isDone)
            assertTrue(state.value.todosWorkbench.historyTodos.none { it.id == "t-hist-1" })
            assertEquals(listOf("t-hist-1" to false, "t-hist-1" to false), patchedCalls)
        } finally {
            scope.cancel()
        }
    }

    @Test
    fun batchResultsAreRoundScopedAndClearedOnWholesaleFailure() {
        val lock = Any()
        val scope = CoroutineScope(SupervisorJob() + Dispatchers.IO)
        val askRound1 = TodoAsk(
            outcome = "decide",
            askedAt = "2026-12-20T09:00:00Z",
            question = "Round 1?",
            options = listOf(TodoDecisionOption(label = "Opt A")),
        )
        val askRound2 = TodoAsk(
            outcome = "decide",
            askedAt = "2026-12-20T09:05:00Z",
            question = "Round 2?",
            options = listOf(TodoDecisionOption(label = "Opt B")),
        )
        val state = MutableStateFlow(
            SpatialUiState(
                hubParity = HubParitySnapshot(todos = listOf(Todo(id = "t-1", title = "Task 1", ask = askRound1))),
            ),
        )
        var failWholesale = false
        val fakeApi = FakeTasksApi(
            onBatch = { _ ->
                if (failWholesale) throw IllegalStateException("gateway timeout")
                TodoDecisionBatchResponse(
                    results = listOf(TodoDecisionBatchResult(todoId = "t-1", ok = false, status = 409, error = "stale round")),
                    succeeded = 0,
                    failed = 1,
                )
            },
        )
        val coordinator = SpatialTodosCoordinator(
            hubStorageLock = lock,
            state = state,
            defaultScope = scope,
            currentGenLocked = { 1L },
            activeScopeLocked = { scope },
            activeLiveConnectionLocked = { null },
            activeDemoHubLocked = { null },
            activeTasksApiLocked = { null },
            apiProvider = { fakeApi },
        )
        try {
            val round1 = SpatialTodosModel.batchableDecisions(state.value.hubParity.todos).single()
            coordinator.stageBatchDecisionOption(round1.roundKey, "Opt A", expectedHubGen = 1L)
            coordinator.submitStagedBatchDecisions(expectedHubGen = 1L)
            awaitCondition { !state.value.todosWorkbench.submittingBatch && round1.roundKey in state.value.todosWorkbench.batchResultsByRoundKey }

            // Refresh swaps t-1 to askRound2 -> new roundKey MUST NOT inherit round1's 409 error!
            state.value = state.value.copy(
                hubParity = HubParitySnapshot(todos = listOf(Todo(id = "t-1", title = "Task 1", ask = askRound2))),
            )
            val round2 = SpatialTodosModel.batchableDecisions(state.value.hubParity.todos).single()
            assertNull(state.value.todosWorkbench.batchResultsByRoundKey[round2.roundKey])

            // Wholesale failure on round2 clears stale batchResultsByRoundKey cleanly.
            failWholesale = true
            coordinator.stageBatchDecisionOption(round2.roundKey, "Opt B", expectedHubGen = 1L)
            coordinator.submitStagedBatchDecisions(expectedHubGen = 1L)
            awaitCondition { !state.value.todosWorkbench.submittingBatch && state.value.todosWorkbench.feedback?.isError == true }
            assertTrue(state.value.todosWorkbench.batchResultsByRoundKey.isEmpty())
        } finally {
            synchronized(lock) { coordinator.clearLocked() }
            scope.cancel()
        }
    }

    @Test
    fun multiManagerBatchDecisionsGroupByOwningManagerWithRequestManager() {
        val lock = Any()
        val scope = CoroutineScope(SupervisorJob() + Dispatchers.IO)
        val defaultTodo = Todo(
            id = "t-default",
            title = "Default manager task",
            manager = null,
            ask = TodoAsk(
                outcome = "decide",
                askedAt = "2026-12-20T09:00:00Z",
                question = "Approve default?",
                options = listOf(TodoDecisionOption(label = "Yes")),
            ),
        )
        val secondaryTodo = Todo(
            id = "t-ops",
            title = "Ops manager task",
            manager = "ops-mgr",
            ask = TodoAsk(
                outcome = "decide",
                askedAt = "2026-12-20T09:05:00Z",
                question = "Approve ops?",
                options = listOf(TodoDecisionOption(label = "Deploy")),
            ),
        )
        val state = MutableStateFlow(
            SpatialUiState(
                hubParity = HubParitySnapshot(todos = listOf(defaultTodo, secondaryTodo)),
            ),
        )
        val observedCalls = mutableListOf<Pair<String, List<String>>>()
        val fakeApi = FakeTasksApi(
            onBatch = { items ->
                val mgr = currentCoroutineContext()[RequestManager]?.id.orEmpty()
                synchronized(observedCalls) { observedCalls += (mgr to items.map { it.todoId }) }
                TodoDecisionBatchResponse(
                    results = items.map { TodoDecisionBatchResult(todoId = it.todoId, ok = true, status = 200) },
                    succeeded = items.size,
                    failed = 0,
                )
            },
        )
        val coordinator = SpatialTodosCoordinator(
            hubStorageLock = lock,
            state = state,
            defaultScope = scope,
            currentGenLocked = { 1L },
            activeScopeLocked = { scope },
            activeLiveConnectionLocked = { null },
            activeDemoHubLocked = { null },
            activeTasksApiLocked = { null },
            apiProvider = { fakeApi },
        )
        try {
            val candidates = SpatialTodosModel.batchableDecisions(state.value.hubParity.todos)
            assertEquals(2, candidates.size)
            val cDef = candidates.first { it.todoId == "t-default" }
            val cOps = candidates.first { it.todoId == "t-ops" }
            coordinator.stageBatchDecisionOption(cDef.roundKey, "Yes", expectedHubGen = 1L)
            coordinator.stageBatchDecisionOption(cOps.roundKey, "Deploy", expectedHubGen = 1L)
            coordinator.submitStagedBatchDecisions(expectedHubGen = 1L)
            awaitCondition {
                !state.value.todosWorkbench.submittingBatch &&
                    state.value.todosWorkbench.feedback?.noticeKind == SpatialTodoNoticeKind.BatchSubmitted
            }
            assertEquals(
                listOf("" to listOf("t-default"), "ops-mgr" to listOf("t-ops")),
                observedCalls,
            )
            assertEquals(2, state.value.todosWorkbench.feedback?.count)
            assertTrue(state.value.todosWorkbench.batchDraftsByRoundKey.isEmpty())
        } finally {
            synchronized(lock) { coordinator.clearLocked() }
            scope.cancel()
        }
    }

    @Test
    fun serverClosedWindowShiftResetsExhaustedHistoryCursorProgress() {
        val lock = Any()
        val scope = CoroutineScope(SupervisorJob() + Dispatchers.IO)
        val state = MutableStateFlow(
            SpatialUiState(
                hubParity = HubParitySnapshot(
                    todos = listOf(Todo(id = "t-done-1", title = "Done 1", doneAt = "2026-12-20T09:00:00Z")),
                    todoClosedCursors = listOf(TodoHistoryCursor("mgr-a", "anchor-1")),
                ),
            ),
        )
        val fakeApi = FakeTasksApi(
            onHistory = { cursor ->
                if (cursor.cursor == "anchor-1") {
                    TodoHistoryPage(
                        todos = listOf(Todo(id = "hist-1", title = "Old 1", doneAt = "2026-12-18T10:00:00Z")),
                        nextCursor = null,
                    )
                } else {
                    TodoHistoryPage(
                        todos = listOf(Todo(id = "hist-new", title = "Newly excluded", doneAt = "2026-12-19T12:00:00Z")),
                        nextCursor = null,
                    )
                }
            },
        )
        val coordinator = SpatialTodosCoordinator(
            hubStorageLock = lock,
            state = state,
            defaultScope = scope,
            currentGenLocked = { 1L },
            activeScopeLocked = { scope },
            activeLiveConnectionLocked = { null },
            activeDemoHubLocked = { null },
            activeTasksApiLocked = { null },
            apiProvider = { fakeApi },
        )
        try {
            coordinator.loadMoreDoneHistory(expectedHubGen = 1L)
            awaitCondition { !state.value.todosWorkbench.historyLoading && state.value.todosWorkbench.historyTodos.size == 1 }
            // Same server anchor stays exhausted.
            assertTrue(
                SpatialTodosModel.effectiveClosedCursors(
                    listOf(TodoHistoryCursor("mgr-a", "anchor-1")),
                    state.value.todosWorkbench.historyCursorProgress,
                ).isEmpty(),
            )
            // Server closed window shifts to a new start cursor -> MUST reset so newly excluded rows are reachable!
            state.value = state.value.copy(
                hubParity = state.value.hubParity.copy(
                    todoClosedCursors = listOf(TodoHistoryCursor("mgr-a", "anchor-2")),
                ),
            )
            assertEquals(
                listOf(TodoHistoryCursor("mgr-a", "anchor-2")),
                SpatialTodosModel.effectiveClosedCursors(
                    state.value.hubParity.todoClosedCursors,
                    state.value.todosWorkbench.historyCursorProgress,
                ),
            )
            coordinator.loadMoreDoneHistory(expectedHubGen = 1L)
            awaitCondition { !state.value.todosWorkbench.historyLoading && state.value.todosWorkbench.historyTodos.size == 2 }
            assertTrue(state.value.todosWorkbench.historyTodos.any { it.id == "hist-new" })
        } finally {
            synchronized(lock) { coordinator.clearLocked() }
            scope.cancel()
        }
    }

    @Test
    fun onDemandTodoDetailGuardsUnknownNotesFencesHubSwitchesAndIsolatesSaveEpochs() {
        val lock = Any()
        val hubGen = AtomicLong(1L)
        val scope = CoroutineScope(SupervisorJob() + Dispatchers.IO)
        val narrowA = Todo(id = "t-a", title = "Task A", notes = "", itemType = "task", updatedAt = "2026-12-28T01:00:00Z")
        val fullB = Todo(id = "t-b", title = "Task B", notes = "Notes B", itemType = "task", updatedAt = "2026-12-28T01:00:00Z")
        val state = MutableStateFlow(
            SpatialUiState(
                hubParity = HubParitySnapshot(todos = listOf(narrowA, fullB)),
                todosWorkbench = SpatialTodosWorkbenchState(
                    detailNeededTodoIds = setOf("t-a"),
                ),
            ),
        )
        val detailGate = kotlinx.coroutines.CompletableDeferred<Unit>()
        val detailEntered = kotlinx.coroutines.CompletableDeferred<Unit>()
        val patches = mutableListOf<Triple<String, String?, String?>>()
        val detailReads = mutableListOf<String>()
        var detailLoadedOnApi = false
        val fakeApi = FakeTasksApi(
            onTodoNeedsDetail = { row -> row.id == "t-a" && !detailLoadedOnApi },
            onTodoDetail = { id ->
                detailReads += id
                if (id == "t-a") {
                    detailEntered.complete(Unit)
                    withTimeout(5_000L) { detailGate.await() }
                    detailLoadedOnApi = true
                    narrowA.copy(notes = "Server old note")
                } else {
                    null
                }
            },
            onPatchTodo = { id, title, notes, _ ->
                patches += Triple(id, title, notes)
                val cur = state.value.hubParity.todos.first { it.id == id }
                cur.copy(
                    title = title ?: cur.title,
                    notes = notes ?: cur.notes,
                    updatedAt = "2026-12-28T02:00:00Z",
                )
            },
        )
        val coordinator = SpatialTodosCoordinator(
            hubStorageLock = lock,
            state = state,
            defaultScope = scope,
            currentGenLocked = { hubGen.get() },
            activeScopeLocked = { scope },
            activeLiveConnectionLocked = { null },
            activeDemoHubLocked = { null },
            activeTasksApiLocked = { null },
            apiProvider = { fakeApi },
        )
        try {
            // Attempting to write notes before detail is loaded refuses PATCH and triggers detail fetch instead.
            coordinator.updateTodoDetails("t-a", null, "Blind overwrite", expectedHubGen = 1L)
            runBlocking { withTimeout(5_000L) { detailEntered.await() } }
            assertTrue(patches.isEmpty())
            assertEquals(listOf("t-a"), detailReads)
            assertTrue(state.value.todosWorkbench.detailByTodoId["t-a"]?.loading == true)

            // Title-only rename succeeds while detail is in flight, and isolates save epoch strictly to t-a.
            coordinator.updateTodoDetails("t-a", "Renamed A", null, expectedHubGen = 1L)
            awaitCondition { "t-a" !in state.value.todosWorkbench.mutatingTodoIds && state.value.todosWorkbench.editSaveEpochsByTodoId["t-a"] == 1L }
            assertEquals(listOf(Triple("t-a", "Renamed A", null)), patches)
            assertNull(state.value.todosWorkbench.editSaveEpochsByTodoId["t-b"])
            assertTrue("t-a" in state.value.todosWorkbench.detailNeededTodoIds)

            // Completing the stale R1 detail read after R2 title rename MUST NOT clobber "Renamed A"
            // or falsely clear detailNeededTodoIds for R2!
            detailGate.complete(Unit)
            awaitCondition { state.value.todosWorkbench.detailByTodoId["t-a"]?.loading == false }
            val afterStaleDetail = state.value.hubParity.todos.first { it.id == "t-a" }
            assertEquals("Renamed A", afterStaleDetail.title)
            assertEquals("2026-12-28T02:00:00Z", afterStaleDetail.updatedAt)
            assertTrue("t-a" in state.value.todosWorkbench.detailNeededTodoIds)
            assertNull(state.value.todosWorkbench.detailByTodoId["t-a"]?.loadedRevision)

            // A fresh R2 detail fetch hydrates the current revision cleanly, allowing subsequent notes edits.
            detailLoadedOnApi = false
            val r2Api = FakeTasksApi(
                onTodoNeedsDetail = { row -> row.id == "t-a" && !detailLoadedOnApi },
                onTodoDetail = { id ->
                    detailReads += id
                    detailLoadedOnApi = true
                    state.value.hubParity.todos.first { it.id == id }.copy(notes = "Server R2 note")
                },
                onPatchTodo = { id, title, notes, _ ->
                    patches += Triple(id, title, notes)
                    val cur = state.value.hubParity.todos.first { it.id == id }
                    cur.copy(
                        title = title ?: cur.title,
                        notes = notes ?: cur.notes,
                        updatedAt = "2026-12-28T03:00:00Z",
                    )
                },
            )
            val r2Coordinator = SpatialTodosCoordinator(
                hubStorageLock = lock,
                state = state,
                defaultScope = scope,
                currentGenLocked = { hubGen.get() },
                activeScopeLocked = { scope },
                activeLiveConnectionLocked = { null },
                activeDemoHubLocked = { null },
                activeTasksApiLocked = { null },
                apiProvider = { r2Api },
            )
            try {
                r2Coordinator.loadTodoDetail("t-a", force = false, expectedHubGen = 1L)
                awaitCondition { "t-a" !in state.value.todosWorkbench.detailNeededTodoIds && state.value.todosWorkbench.detailByTodoId["t-a"]?.loading == false }
                assertEquals("Renamed A", state.value.hubParity.todos.first { it.id == "t-a" }.title)
                assertEquals("Server R2 note", state.value.hubParity.todos.first { it.id == "t-a" }.notes)

                // Now explicit notes edit works cleanly and bumps only t-a's edit save epoch.
                r2Coordinator.updateTodoDetails("t-a", null, "Server R2 note\nAppended", expectedHubGen = 1L)
                awaitCondition { state.value.todosWorkbench.editSaveEpochsByTodoId["t-a"] == 2L }
                assertEquals("Server R2 note\nAppended", state.value.hubParity.todos.first { it.id == "t-a" }.notes)

                // Stale hubGen detail requests are ignored.
                hubGen.set(2L)
                val readsBeforeStaleGen = detailReads.size
                r2Coordinator.loadTodoDetail("t-a", force = true, expectedHubGen = 1L)
                assertEquals(readsBeforeStaleGen, detailReads.size)
            } finally {
                synchronized(lock) { r2Coordinator.clearLocked() }
            }
        } finally {
            synchronized(lock) { coordinator.clearLocked() }
            scope.cancel()
        }
    }

    @Test
    fun staleDetailAndParityResponsesCannotRestoreOldNotesOrBypassAtomicGuard() {
        val lock = Any()
        val scope = CoroutineScope(SupervisorJob() + Dispatchers.IO)
        val r1Hydrated = Todo(id = "t-race", title = "Title R1", notes = "Notes R1", itemType = "task", updatedAt = "2026-12-28T01:00:00Z")
        val state = MutableStateFlow(
            SpatialUiState(
                hubParity = HubParitySnapshot(todos = listOf(r1Hydrated)),
                todosWorkbench = SpatialTodosWorkbenchState(
                    detailByTodoId = mapOf("t-race" to SpatialTodoDetailEntry(loading = false, loadedRevision = "2026-12-28T01:00:00Z")),
                ),
            ),
        )
        val patches = mutableListOf<Triple<String, String?, String?>>()
        val detailReads = mutableListOf<String>()
        var apiHydratedRev: String? = "2026-12-28T01:00:00Z"
        val r1DetailGate = kotlinx.coroutines.CompletableDeferred<Unit>()
        val r1DetailEntered = kotlinx.coroutines.CompletableDeferred<Unit>()
        val fakeApi = FakeTasksApi(
            onTodoNeedsDetail = { row -> row.itemType == "task" && apiHydratedRev != row.updatedAt },
            onTodoDetail = { id ->
                detailReads += id
                if (detailReads.size == 1) {
                    r1DetailEntered.complete(Unit)
                    withTimeout(5_000L) { r1DetailGate.await() }
                    r1Hydrated // Delayed stale R1 detail response
                } else {
                    val cur = state.value.hubParity.todos.first { it.id == id }
                    apiHydratedRev = cur.updatedAt
                    cur.copy(notes = "Fresh R3 server notes")
                }
            },
            onPatchTodo = { id, title, notes, _ ->
                patches += Triple(id, title, notes)
                val cur = state.value.hubParity.todos.first { it.id == id }
                cur.copy(
                    title = title ?: cur.title,
                    notes = notes ?: cur.notes,
                    updatedAt = "2026-12-28T02:00:00Z",
                )
            },
        )
        val todosCoordinator = SpatialTodosCoordinator(
            hubStorageLock = lock,
            state = state,
            defaultScope = scope,
            currentGenLocked = { 1L },
            activeScopeLocked = { scope },
            activeLiveConnectionLocked = { null },
            activeDemoHubLocked = { null },
            activeTasksApiLocked = { null },
            apiProvider = { fakeApi },
        )
        val parityCoordinator = SpatialParityCoordinator(
            hubStorageLock = lock,
            state = state,
            defaultScope = scope,
            currentGenLocked = { 1L },
            activeScopeLocked = { scope },
            activeLiveConnectionLocked = { null },
            activeDemoHubLocked = { null },
            activeChatTransportLocked = { null },
            activeInboxTransportLocked = { null },
            activeTasksApiLocked = { fakeApi },
            activeExtensionManagementLocked = { null },
            activeTokenLocked = { null },
            activeHubUrlLocked = { null },
            isCurrentHubGen = { it == 1L },
            isCurrentLiveConnection = { _, _ -> false },
            onSelectAssistantSession = { _, _, _ -> },
            onSnapshotTodoMutationSeqsLocked = { todosCoordinator.snapshotTodoMutationSeqsLocked() },
            onCurrentTodoMutationSeqLocked = { id -> todosCoordinator.currentTodoMutationSeqLocked(id) },
            onNoteTodoMutatedLocked = { id -> todosCoordinator.noteExternalTodoMutationLocked(id) },
            onCurrentTodoInvalidationGenLocked = { id -> todosCoordinator.currentTodoInvalidationGenLocked(id) },
            onInvalidateTodoDetailReadLocked = { id -> todosCoordinator.invalidateTodoDetailReadLocked(id) },
            onCancelSupersededDetailReadLocked = { id -> todosCoordinator.cancelSupersededDetailReadLocked(id) },
        )
        try {
            // 1. Capture parity start seqs before local title-only save R1 -> R2.
            val startMutSeqs = synchronized(lock) { todosCoordinator.snapshotTodoMutationSeqsLocked() }
            todosCoordinator.updateTodoDetails("t-race", "Title R2", null, expectedHubGen = 1L)
            awaitCondition { state.value.todosWorkbench.editSaveEpochsByTodoId["t-race"] == 1L }
            assertEquals("Title R2", state.value.hubParity.todos.single().title)
            assertEquals("2026-12-28T02:00:00Z", state.value.hubParity.todos.single().updatedAt)
            // Title-only save on a Core task does NOT assert R2 notes are hydrated when API reports detail needed.
            assertTrue("t-race" in state.value.todosWorkbench.detailNeededTodoIds)
            assertNull(state.value.todosWorkbench.detailByTodoId["t-race"]?.loadedRevision)

            // 2. Stale in-flight R1 parity arrives (even with todoDetailNeededIds=emptySet() as if API had R1 cached).
            synchronized(lock) {
                parityCoordinator.applyParityResultLocked(
                    hubGen = 1L,
                    dashboardOrderSeq = 1L,
                    todos = listOf(r1Hydrated),
                    todoDetailNeededIds = emptySet(),
                    todoMutationStartSeqs = startMutSeqs,
                )
            }
            // Local R2 title and detail-needed guard MUST survive stale R1 parity!
            assertEquals("Title R2", state.value.hubParity.todos.single().title)
            assertEquals("2026-12-28T02:00:00Z", state.value.hubParity.todos.single().updatedAt)
            assertTrue("t-race" in state.value.todosWorkbench.detailNeededTodoIds)
            assertNull(state.value.todosWorkbench.detailByTodoId["t-race"]?.loadedRevision)

            // 3. Start detail load (will return stale R1), then remote parity advances row to R3 before R1 detail lands.
            todosCoordinator.loadTodoDetail("t-race", force = false, expectedHubGen = 1L)
            runBlocking { withTimeout(5_000L) { r1DetailEntered.await() } }
            val r3Narrow = Todo(id = "t-race", title = "Title R3", notes = "", itemType = "task", updatedAt = "2026-12-28T03:00:00Z")
            val seqsAfterR2 = synchronized(lock) { todosCoordinator.snapshotTodoMutationSeqsLocked() }
            synchronized(lock) {
                parityCoordinator.applyParityResultLocked(
                    hubGen = 1L,
                    dashboardOrderSeq = 2L,
                    todos = listOf(r3Narrow),
                    todoDetailNeededIds = setOf("t-race"),
                    todoMutationStartSeqs = seqsAfterR2,
                )
            }
            assertEquals("Title R3", state.value.hubParity.todos.single().title)
            // Release delayed R1 detail response: MUST be rejected as older than R3!
            r1DetailGate.complete(Unit)
            awaitCondition { state.value.todosWorkbench.detailByTodoId["t-race"]?.loading == false }
            assertEquals("Title R3", state.value.hubParity.todos.single().title)
            assertEquals("", state.value.hubParity.todos.single().notes)
            assertTrue("t-race" in state.value.todosWorkbench.detailNeededTodoIds)
            assertNull(state.value.todosWorkbench.detailByTodoId["t-race"]?.loadedRevision)

            // 4. Atomic check-to-PATCH guard: even if caller attempts notes write immediately against R3,
            // it blocks PATCH (count stays 1) and triggers a fresh detail fetch instead!
            val patchesBefore = patches.size
            todosCoordinator.updateTodoDetails("t-race", null, "Stale overwrite attempt", expectedHubGen = 1L)
            awaitCondition { "t-race" !in state.value.todosWorkbench.detailNeededTodoIds && state.value.todosWorkbench.detailByTodoId["t-race"]?.loading == false }
            assertEquals(patchesBefore, patches.size)
            assertEquals(2, detailReads.size)
            assertEquals("Fresh R3 server notes", state.value.hubParity.todos.single().notes)
            assertEquals("2026-12-28T03:00:00Z", state.value.todosWorkbench.detailByTodoId["t-race"]?.loadedRevision)

            // 5. HTTP cache advances to R4 before parity publishes it to UI: local state still shows R3 hydrated,
            // yet api.todoNeedsDetail(R3) returns true -> notes PATCH MUST be blocked and trigger detail fetch!
            apiHydratedRev = "2026-12-28T04:00:00Z"
            val patchesBeforeApiAdvance = patches.size
            val detailReadsBeforeApiAdvance = detailReads.size
            todosCoordinator.updateTodoDetails("t-race", null, "Stale R3 overwrite before parity lands", expectedHubGen = 1L)
            awaitCondition { detailReads.size == detailReadsBeforeApiAdvance + 1 && state.value.todosWorkbench.detailByTodoId["t-race"]?.loading == false }
            assertEquals(patchesBeforeApiAdvance, patches.size)
        } finally {
            synchronized(lock) { todosCoordinator.clearLocked() }
            scope.cancel()
        }
    }

    @Test
    fun delayedMutationResponsesAndRollbackDoNotOverwriteNewerParityRow() {
        val lock = Any()
        val scope = CoroutineScope(SupervisorJob() + Dispatchers.IO)
        val r1 = Todo(id = "t-mut", title = "Title R1", notes = "Notes R1", itemType = "task", updatedAt = "2026-12-28T01:00:00Z")
        val state = MutableStateFlow(
            SpatialUiState(
                hubParity = HubParitySnapshot(todos = listOf(r1)),
                todosWorkbench = SpatialTodosWorkbenchState(
                    detailByTodoId = mapOf("t-mut" to SpatialTodoDetailEntry(loading = false, loadedRevision = "2026-12-28T01:00:00Z")),
                ),
            ),
        )
        val patchEntered = kotlinx.coroutines.CompletableDeferred<Unit>()
        val patchGate = kotlinx.coroutines.CompletableDeferred<Unit>()
        val doneEntered = kotlinx.coroutines.CompletableDeferred<Unit>()
        val doneGate = kotlinx.coroutines.CompletableDeferred<Unit>()
        var failDone = false
        val fakeApi = FakeTasksApi(
            onTodoNeedsDetail = { row -> row.itemType == "task" && row.notes.isEmpty() },
            onPatchTodo = { id, title, notes, done ->
                if (done != null) {
                    doneEntered.complete(Unit)
                    withTimeout(5_000L) { doneGate.await() }
                    if (failDone) error("network down")
                    r1.copy(doneAt = "2026-12-28T02:00:00Z", updatedAt = "2026-12-28T02:00:00Z")
                } else {
                    patchEntered.complete(Unit)
                    withTimeout(5_000L) { patchGate.await() }
                    r1.copy(
                        title = title ?: r1.title,
                        notes = notes ?: r1.notes,
                        updatedAt = "2026-12-28T02:00:00Z",
                    )
                }
            },
        )
        val todosCoordinator = SpatialTodosCoordinator(
            hubStorageLock = lock,
            state = state,
            defaultScope = scope,
            currentGenLocked = { 1L },
            activeScopeLocked = { scope },
            activeLiveConnectionLocked = { null },
            activeDemoHubLocked = { null },
            activeTasksApiLocked = { null },
            apiProvider = { fakeApi },
        )
        val parityCoordinator = SpatialParityCoordinator(
            hubStorageLock = lock,
            state = state,
            defaultScope = scope,
            currentGenLocked = { 1L },
            activeScopeLocked = { scope },
            activeLiveConnectionLocked = { null },
            activeDemoHubLocked = { null },
            activeChatTransportLocked = { null },
            activeInboxTransportLocked = { null },
            activeTasksApiLocked = { fakeApi },
            activeExtensionManagementLocked = { null },
            activeTokenLocked = { null },
            activeHubUrlLocked = { null },
            isCurrentHubGen = { it == 1L },
            isCurrentLiveConnection = { _, _ -> false },
            onSelectAssistantSession = { _, _, _ -> },
            onSnapshotTodoMutationSeqsLocked = { todosCoordinator.snapshotTodoMutationSeqsLocked() },
            onCurrentTodoMutationSeqLocked = { id -> todosCoordinator.currentTodoMutationSeqLocked(id) },
            onNoteTodoMutatedLocked = { id -> todosCoordinator.noteExternalTodoMutationLocked(id) },
            onCurrentTodoInvalidationGenLocked = { id -> todosCoordinator.currentTodoInvalidationGenLocked(id) },
            onInvalidateTodoDetailReadLocked = { id -> todosCoordinator.invalidateTodoDetailReadLocked(id) },
            onCancelSupersededDetailReadLocked = { id -> todosCoordinator.cancelSupersededDetailReadLocked(id) },
        )
        try {
            // 1. Start notes PATCH from R1 -> will resolve with R2 (02:00:00Z).
            todosCoordinator.updateTodoDetails("t-mut", null, "Notes R2", expectedHubGen = 1L)
            runBlocking { withTimeout(5_000L) { patchEntered.await() } }

            // 2. While PATCH is in flight, parity applies newer remote R3 (03:00:00Z, narrow).
            val r3 = Todo(id = "t-mut", title = "Title R3", notes = "", itemType = "task", updatedAt = "2026-12-28T03:00:00Z")
            synchronized(lock) {
                parityCoordinator.applyParityResultLocked(
                    hubGen = 1L,
                    dashboardOrderSeq = 1L,
                    todos = listOf(r3),
                    todoDetailNeededIds = setOf("t-mut"),
                )
            }
            assertEquals("Title R3", state.value.hubParity.todos.single().title)
            assertTrue("t-mut" in state.value.todosWorkbench.detailNeededTodoIds)

            // 3. Delayed R2 PATCH finishes: MUST NOT downgrade R3, clear detailNeededTodoIds, bump save epoch, or report Saved!
            patchGate.complete(Unit)
            awaitCondition { "t-mut" !in state.value.todosWorkbench.mutatingTodoIds }
            assertEquals("Title R3", state.value.hubParity.todos.single().title)
            assertEquals("2026-12-28T03:00:00Z", state.value.hubParity.todos.single().updatedAt)
            assertEquals("", state.value.hubParity.todos.single().notes)
            assertTrue("t-mut" in state.value.todosWorkbench.detailNeededTodoIds)
            assertNull(state.value.todosWorkbench.detailByTodoId["t-mut"]?.loadedRevision)
            assertEquals(0L, state.value.todosWorkbench.editSaveEpoch)
            assertNull(state.value.todosWorkbench.editSaveEpochsByTodoId["t-mut"])
            assertNull(state.value.todosWorkbench.feedback)

            // 4. Start setTodoDone on R3 (will fail), then parity applies newer R4 (04:00:00Z) before failure lands.
            failDone = true
            parityCoordinator.setTodoDone("t-mut", done = true)
            runBlocking { withTimeout(5_000L) { doneEntered.await() } }
            val r4 = Todo(id = "t-mut", title = "Title R4", notes = "", itemType = "task", updatedAt = "2026-12-28T04:00:00Z")
            synchronized(lock) {
                parityCoordinator.applyParityResultLocked(
                    hubGen = 1L,
                    dashboardOrderSeq = 2L,
                    todos = listOf(r4),
                    todoDetailNeededIds = setOf("t-mut"),
                )
            }
            // Failure rollback MUST NOT restore R3 over newer R4!
            doneGate.complete(Unit)
            awaitCondition { "t-mut" !in state.value.mutatingTodoIds }
            assertEquals("Title R4", state.value.hubParity.todos.single().title)
            assertEquals("2026-12-28T04:00:00Z", state.value.hubParity.todos.single().updatedAt)
        } finally {
            synchronized(lock) { todosCoordinator.clearLocked() }
            scope.cancel()
        }
    }

    @Test
    fun historyPromotionRollbackAndNonEmptyStaleCachedNotesStayConsistent() {
        val lock = Any()
        val scope = CoroutineScope(SupervisorJob() + Dispatchers.IO)
        val histHydrated = Todo(
            id = "t-hist",
            title = "Hist R2",
            notes = "Full R2 notes",
            doneAt = "2026-12-28T02:00:00Z",
            itemType = "task",
            updatedAt = "2026-12-28T02:00:00Z",
        )
        val histNarrow = Todo(
            id = "t-hist-narrow",
            title = "Narrow Hist",
            notes = "",
            doneAt = "2026-12-28T01:00:00Z",
            itemType = "task",
            updatedAt = "2026-12-28T01:00:00Z",
        )
        val staleCachedPrimary = Todo(
            id = "t-stale-notes",
            title = "Row R3",
            notes = "Stale cached notes from R1",
            itemType = "task",
            updatedAt = "2026-12-28T03:00:00Z",
        )
        val state = MutableStateFlow(
            SpatialUiState(
                hubParity = HubParitySnapshot(todos = listOf(staleCachedPrimary)),
                todosWorkbench = SpatialTodosWorkbenchState(
                    historyTodos = listOf(histHydrated, histNarrow),
                    detailNeededTodoIds = setOf("t-hist-narrow", "t-stale-notes"),
                    detailByTodoId = mapOf(
                        "t-hist" to SpatialTodoDetailEntry(loading = false, loadedRevision = "2026-12-28T02:00:00Z"),
                        "t-hist-narrow" to SpatialTodoDetailEntry(loading = false, error = "prior timeout"),
                    ),
                ),
            ),
        )
        val detailEntered = kotlinx.coroutines.CompletableDeferred<Unit>()
        val detailGate = kotlinx.coroutines.CompletableDeferred<Unit>()
        val reopenEntered = kotlinx.coroutines.CompletableDeferred<Unit>()
        val reopenGate = kotlinx.coroutines.CompletableDeferred<Unit>()
        val unversionedDetailEntered = kotlinx.coroutines.CompletableDeferred<Unit>()
        val unversionedDetailGate = kotlinx.coroutines.CompletableDeferred<Unit>()
        var failReopen = true
        var staleNotesHydratedRev: String? = null
        val fakeApi = FakeTasksApi(
            onTodoNeedsDetail = { row ->
                row.id in setOf("t-hist-narrow", "t-unversioned") ||
                    (row.id == "t-stale-notes" && staleNotesHydratedRev != row.updatedAt)
            },
            onTodoDetail = { id ->
                when (id) {
                    "t-stale-notes" -> {
                        detailEntered.complete(Unit)
                        withTimeout(5_000L) { detailGate.await() }
                        staleNotesHydratedRev = staleCachedPrimary.updatedAt
                        // Server cleared notes on R3.
                        staleCachedPrimary.copy(notes = "")
                    }
                    "t-unversioned" -> {
                        unversionedDetailEntered.complete(Unit)
                        withTimeout(5_000L) { unversionedDetailGate.await() }
                        Todo(id = "t-unversioned", title = "Unversioned", notes = "Stale notes", itemType = "task", updatedAt = null)
                    }
                    else -> null
                }
            },
            onPatchTodo = { id, title, _, done ->
                when (id) {
                    "t-hist-narrow" -> {
                        if (failReopen) {
                            reopenEntered.complete(Unit)
                            withTimeout(5_000L) { reopenGate.await() }
                            error("reopen failed")
                        } else {
                            histNarrow.copy(doneAt = null, reopenedAt = "2026-12-28T04:00:00Z", updatedAt = "2026-12-28T04:00:00Z")
                        }
                    }
                    "t-stale-notes" -> staleCachedPrimary.copy(
                        title = title ?: staleCachedPrimary.title,
                        // Same revision R3 local title rename while detail load is in flight.
                        updatedAt = "2026-12-28T03:00:00Z",
                    )
                    else -> error("unexpected id=$id")
                }
            },
        )
        val todosCoordinator = SpatialTodosCoordinator(
            hubStorageLock = lock,
            state = state,
            defaultScope = scope,
            currentGenLocked = { 1L },
            activeScopeLocked = { scope },
            activeLiveConnectionLocked = { null },
            activeDemoHubLocked = { null },
            activeTasksApiLocked = { null },
            apiProvider = { fakeApi },
        )
        val parityCoordinator = SpatialParityCoordinator(
            hubStorageLock = lock,
            state = state,
            defaultScope = scope,
            currentGenLocked = { 1L },
            activeScopeLocked = { scope },
            activeLiveConnectionLocked = { null },
            activeDemoHubLocked = { null },
            activeChatTransportLocked = { null },
            activeInboxTransportLocked = { null },
            activeTasksApiLocked = { fakeApi },
            activeExtensionManagementLocked = { null },
            activeTokenLocked = { null },
            activeHubUrlLocked = { null },
            isCurrentHubGen = { it == 1L },
            isCurrentLiveConnection = { _, _ -> false },
            onSelectAssistantSession = { _, _, _ -> },
            onSnapshotTodoMutationSeqsLocked = { todosCoordinator.snapshotTodoMutationSeqsLocked() },
            onCurrentTodoMutationSeqLocked = { id -> todosCoordinator.currentTodoMutationSeqLocked(id) },
            onNoteTodoMutatedLocked = { id -> todosCoordinator.noteExternalTodoMutationLocked(id) },
            onCurrentTodoInvalidationGenLocked = { id -> todosCoordinator.currentTodoInvalidationGenLocked(id) },
            onInvalidateTodoDetailReadLocked = { id -> todosCoordinator.invalidateTodoDetailReadLocked(id) },
            onCancelSupersededDetailReadLocked = { id -> todosCoordinator.cancelSupersededDetailReadLocked(id) },
        )
        try {
            // 1. Parity promotes hydrated history row t-hist with a narrow R2 summary: full R2 notes MUST survive!
            synchronized(lock) {
                parityCoordinator.applyParityResultLocked(
                    hubGen = 1L,
                    dashboardOrderSeq = 1L,
                    todos = listOf(
                        staleCachedPrimary,
                        histHydrated.copy(notes = ""),
                    ),
                    todoDetailNeededIds = setOf("t-hist", "t-stale-notes"),
                )
            }
            val promoted = state.value.hubParity.todos.first { it.id == "t-hist" }
            assertEquals("Full R2 notes", promoted.notes)
            assertFalse("t-hist" in state.value.todosWorkbench.detailNeededTodoIds)

            // 2. Optimistic reopen on history-only narrow row followed by parity omitting it, then failure rollback:
            // rollback MUST restore t-hist-narrow into detailNeededTodoIds!
            parityCoordinator.setTodoDone("t-hist-narrow", done = false)
            runBlocking { withTimeout(5_000L) { reopenEntered.await() } }
            synchronized(lock) {
                parityCoordinator.applyParityResultLocked(
                    hubGen = 1L,
                    dashboardOrderSeq = 2L,
                    todos = listOf(staleCachedPrimary, promoted),
                    todoDetailNeededIds = setOf("t-stale-notes"),
                )
            }
            assertFalse("t-hist-narrow" in state.value.todosWorkbench.detailNeededTodoIds)
            reopenGate.complete(Unit)
            awaitCondition { "t-hist-narrow" !in state.value.mutatingTodoIds }
            assertTrue(state.value.todosWorkbench.historyTodos.any { it.id == "t-hist-narrow" })
            assertTrue("t-hist-narrow" in state.value.todosWorkbench.detailNeededTodoIds)
            assertEquals("prior timeout", state.value.todosWorkbench.detailByTodoId["t-hist-narrow"]?.error)

            // 3. Row with stale non-empty cached notes + same-revision title rename + intervening parity during pending detail GET:
            // detailNeededTodoIds MUST stay set while loading, and authoritative cleared server notes ("") MUST replace stale cached notes!
            todosCoordinator.loadTodoDetail("t-stale-notes", force = false, expectedHubGen = 1L)
            runBlocking { withTimeout(5_000L) { detailEntered.await() } }
            todosCoordinator.updateTodoDetails("t-stale-notes", "Row R3 Renamed", null, expectedHubGen = 1L)
            awaitCondition { state.value.todosWorkbench.editSaveEpochsByTodoId["t-stale-notes"] == 1L }
            // Parity arrives while detail GET is still loading (even with empty todoDetailNeededIds): MUST keep detailNeededTodoIds!
            synchronized(lock) {
                parityCoordinator.applyParityResultLocked(
                    hubGen = 1L,
                    dashboardOrderSeq = 3L,
                    todos = listOf(staleCachedPrimary.copy(title = "Row R3 Renamed"), promoted),
                    todoDetailNeededIds = emptySet(),
                    todoMutationStartSeqs = synchronized(lock) { todosCoordinator.snapshotTodoMutationSeqsLocked() },
                )
            }
            assertTrue("t-stale-notes" in state.value.todosWorkbench.detailNeededTodoIds)
            detailGate.complete(Unit)
            awaitCondition { "t-stale-notes" !in state.value.todosWorkbench.detailNeededTodoIds && state.value.todosWorkbench.detailByTodoId["t-stale-notes"]?.loading == false }
            val settled = state.value.hubParity.todos.first { it.id == "t-stale-notes" }
            assertEquals("Row R3 Renamed", settled.title)
            assertEquals("", settled.notes)

            // 4. Same-revision parity (started AFTER the rename!) carrying stale non-empty R1 notes AND a fresh
            // priority change MUST update priority while preserving the authoritative cleared notes ("")!
            val seqsAfterRename = synchronized(lock) { todosCoordinator.snapshotTodoMutationSeqsLocked() }
            synchronized(lock) {
                parityCoordinator.applyParityResultLocked(
                    hubGen = 1L,
                    dashboardOrderSeq = 4L,
                    todos = listOf(
                        staleCachedPrimary.copy(
                            title = "Row R3 Renamed",
                            notes = "Stale cached notes from R1",
                            priority = "high",
                        ),
                        promoted,
                    ),
                    todoDetailNeededIds = setOf("t-stale-notes"),
                    todoMutationStartSeqs = seqsAfterRename,
                )
            }
            val afterParityClearCheck = state.value.hubParity.todos.first { it.id == "t-stale-notes" }
            assertEquals("high", afterParityClearCheck.priority)
            assertEquals("", afterParityClearCheck.notes)
            assertFalse("t-stale-notes" in state.value.todosWorkbench.detailNeededTodoIds)

            // 5. Reverse completion order: detail clears R3 notes FIRST, then a delayed same-revision title-only
            // receipt carrying stale cached notes arrives SECOND -> cleared notes MUST survive!
            todosCoordinator.updateTodoDetails("t-stale-notes", "Row R3 Final", null, expectedHubGen = 1L)
            awaitCondition { state.value.todosWorkbench.editSaveEpochsByTodoId["t-stale-notes"] == 2L }
            val afterReverseTitle = state.value.hubParity.todos.first { it.id == "t-stale-notes" }
            assertEquals("Row R3 Final", afterReverseTitle.title)
            assertEquals("", afterReverseTitle.notes)
            assertFalse("t-stale-notes" in state.value.todosWorkbench.detailNeededTodoIds)

            // 6. Successful history-only reopen promotion followed by an older parity snapshot that OMITS the
            // promoted history row MUST preserve the promoted row in hubParity.todos!
            val seqsBeforePromotion = synchronized(lock) { todosCoordinator.snapshotTodoMutationSeqsLocked() }
            failReopen = false
            parityCoordinator.setTodoDone("t-hist-narrow", done = false)
            awaitCondition { "t-hist-narrow" !in state.value.mutatingTodoIds && state.value.hubParity.todos.any { it.id == "t-hist-narrow" } }
            synchronized(lock) {
                parityCoordinator.applyParityResultLocked(
                    hubGen = 1L,
                    dashboardOrderSeq = 5L,
                    todos = listOf(promoted, afterReverseTitle),
                    todoDetailNeededIds = emptySet(),
                    todoMutationStartSeqs = seqsBeforePromotion,
                )
            }
            assertTrue(state.value.hubParity.todos.any { it.id == "t-hist-narrow" && !it.isDone })

            // 7. Unversioned detail GET invalidated mid-flight by an unversioned parity summary MUST be rejected
            // and keep detailNeededTodoIds set so stale notes cannot unlock a PATCH!
            val unversioned = Todo(id = "t-unversioned", title = "Unversioned", notes = "", itemType = "task", updatedAt = null)
            synchronized(lock) {
                parityCoordinator.applyParityResultLocked(
                    hubGen = 1L,
                    dashboardOrderSeq = 6L,
                    todos = listOf(unversioned, promoted, afterReverseTitle),
                    todoDetailNeededIds = setOf("t-unversioned"),
                    todoMutationStartSeqs = synchronized(lock) { todosCoordinator.snapshotTodoMutationSeqsLocked() },
                )
            }
            todosCoordinator.loadTodoDetail("t-unversioned", force = false, expectedHubGen = 1L)
            runBlocking { withTimeout(5_000L) { unversionedDetailEntered.await() } }
            synchronized(lock) {
                parityCoordinator.applyParityResultLocked(
                    hubGen = 1L,
                    dashboardOrderSeq = 7L,
                    todos = listOf(unversioned.copy(title = "Unversioned Updated"), promoted, afterReverseTitle),
                    todoDetailNeededIds = setOf("t-unversioned"),
                    todoMutationStartSeqs = synchronized(lock) { todosCoordinator.snapshotTodoMutationSeqsLocked() },
                )
            }
            unversionedDetailGate.complete(Unit)
            awaitCondition { state.value.todosWorkbench.detailByTodoId["t-unversioned"]?.loading == false }
            val unversionedAfter = state.value.hubParity.todos.first { it.id == "t-unversioned" }
            assertEquals("Unversioned Updated", unversionedAfter.title)
            assertEquals("", unversionedAfter.notes)
            assertTrue("t-unversioned" in state.value.todosWorkbench.detailNeededTodoIds)
            assertNull(state.value.todosWorkbench.detailByTodoId["t-unversioned"]?.loadedRevision)
        } finally {
            synchronized(lock) { todosCoordinator.clearLocked() }
            scope.cancel()
        }
    }

    @Test
    fun delayedUnversionedPatchRejectedWhile304AndResolvedActionsStaySafe() {
        val lock = Any()
        val scope = CoroutineScope(SupervisorJob() + Dispatchers.IO)
        val unvHydrated = Todo(id = "t-unv", title = "Unversioned", notes = "Original", itemType = "task", updatedAt = null)
        val askObj = TodoAsk(
            outcome = "decide",
            askedAt = "2026-12-28T01:00:00Z",
            question = "Ship?",
            options = listOf(TodoDecisionOption(label = "Yes")),
        )
        val actionTask = Todo(
            id = "t-act",
            title = "Action Task",
            notes = "",
            itemType = "task",
            updatedAt = "2026-12-28T01:00:00Z",
            ask = askObj,
            planId = "plan-1",
        )
        val state = MutableStateFlow(
            SpatialUiState(
                hubParity = HubParitySnapshot(todos = listOf(unvHydrated, actionTask)),
                todosWorkbench = SpatialTodosWorkbenchState(
                    detailNeededTodoIds = setOf("t-act"),
                    detailByTodoId = mapOf(
                        "t-unv" to SpatialTodoDetailEntry(loading = false, loadedRevision = ""),
                    ),
                ),
            ),
        )
        val patch1Entered = kotlinx.coroutines.CompletableDeferred<Unit>()
        val patch1Gate = kotlinx.coroutines.CompletableDeferred<Unit>()
        val patch2Entered = kotlinx.coroutines.CompletableDeferred<Unit>()
        val patch2Gate = kotlinx.coroutines.CompletableDeferred<Unit>()
        val actDetailEntered = kotlinx.coroutines.CompletableDeferred<Unit>()
        val actDetailGate = kotlinx.coroutines.CompletableDeferred<Unit>()
        var unvCacheHydrated = true
        var actHydrated = false
        var patchCall = 0
        val fakeApi = FakeTasksApi(
            onTodoNeedsDetail = { row ->
                when (row.id) {
                    "t-unv" -> !unvCacheHydrated
                    "t-act" -> !actHydrated
                    else -> false
                }
            },
            onTodoDetail = { id ->
                if (id == "t-act") {
                    actDetailEntered.complete(Unit)
                    withTimeout(5_000L) { actDetailGate.await() }
                    actHydrated = true
                    actionTask.copy(notes = "Hydrated action notes")
                } else {
                    null
                }
            },
            onPatchTodo = { id, _, notes, _ ->
                patchCall++
                if (patchCall == 1) {
                    patch1Entered.complete(Unit)
                    withTimeout(5_000L) { patch1Gate.await() }
                } else {
                    patch2Entered.complete(Unit)
                    withTimeout(5_000L) { patch2Gate.await() }
                }
                Todo(id = id, title = "Unversioned", notes = notes.orEmpty(), itemType = "task", updatedAt = null)
            },
        )
        val todosCoordinator = SpatialTodosCoordinator(
            hubStorageLock = lock,
            state = state,
            defaultScope = scope,
            currentGenLocked = { 1L },
            activeScopeLocked = { scope },
            activeLiveConnectionLocked = { null },
            activeDemoHubLocked = { null },
            activeTasksApiLocked = { null },
            apiProvider = { fakeApi },
        )
        val parityCoordinator = SpatialParityCoordinator(
            hubStorageLock = lock,
            state = state,
            defaultScope = scope,
            currentGenLocked = { 1L },
            activeScopeLocked = { scope },
            activeLiveConnectionLocked = { null },
            activeDemoHubLocked = { null },
            activeChatTransportLocked = { null },
            activeInboxTransportLocked = { null },
            activeTasksApiLocked = { fakeApi },
            activeExtensionManagementLocked = { null },
            activeTokenLocked = { null },
            activeHubUrlLocked = { null },
            isCurrentHubGen = { it == 1L },
            isCurrentLiveConnection = { _, _ -> false },
            onSelectAssistantSession = { _, _, _ -> },
            onSnapshotTodoMutationSeqsLocked = { todosCoordinator.snapshotTodoMutationSeqsLocked() },
            onCurrentTodoMutationSeqLocked = { id -> todosCoordinator.currentTodoMutationSeqLocked(id) },
            onNoteTodoMutatedLocked = { id -> todosCoordinator.noteExternalTodoMutationLocked(id) },
            onCurrentTodoInvalidationGenLocked = { id -> todosCoordinator.currentTodoInvalidationGenLocked(id) },
            onInvalidateTodoDetailReadLocked = { id -> todosCoordinator.invalidateTodoDetailReadLocked(id) },
            onCancelSupersededDetailReadLocked = { id -> todosCoordinator.cancelSupersededDetailReadLocked(id) },
        )
        try {
            // 1. Start notes PATCH on hydrated unversioned task; simulate newer unversioned summary arriving in
            // HTTP cache while parity still awaits other requests (before applyParityResultLocked).
            val parityStartSeqs = synchronized(lock) { todosCoordinator.snapshotTodoMutationSeqsLocked() }
            todosCoordinator.updateTodoDetails("t-unv", null, "Stale draft", expectedHubGen = 1L)
            runBlocking { withTimeout(5_000L) { patch1Entered.await() } }
            unvCacheHydrated = false // HTTP cache superseded by newer unversioned summary!
            patch1Gate.complete(Unit)
            awaitCondition { "t-unv" !in state.value.todosWorkbench.mutatingTodoIds }
            // Superseded unversioned PATCH MUST be rejected without advancing commit seq, epoch, or Saved feedback!
            assertEquals("Original", state.value.hubParity.todos.first { it.id == "t-unv" }.notes)
            assertNull(state.value.todosWorkbench.editSaveEpochsByTodoId["t-unv"])
            assertNull(state.value.todosWorkbench.feedback)

            // Pending parity now finishes with the newer unversioned summary -> MUST be accepted (not discarded)!
            val remoteUnv = Todo(id = "t-unv", title = "Remote update", notes = "", itemType = "task", updatedAt = null)
            synchronized(lock) {
                parityCoordinator.applyParityResultLocked(
                    hubGen = 1L,
                    dashboardOrderSeq = 1L,
                    todos = listOf(remoteUnv, actionTask),
                    todoDetailNeededIds = setOf("t-unv", "t-act"),
                    todoMutationStartSeqs = parityStartSeqs,
                )
            }
            assertEquals("Remote update", state.value.hubParity.todos.first { it.id == "t-unv" }.title)
            assertTrue("t-unv" in state.value.todosWorkbench.detailNeededTodoIds)

            // 2. Re-hydrate unversioned task; unchanged 304 parity during legitimate notes PATCH MUST NOT invalidate it!
            val freshUnv = remoteUnv.copy(notes = "Fresh notes")
            unvCacheHydrated = true
            state.value = state.value.copy(
                hubParity = state.value.hubParity.copy(todos = listOf(freshUnv, actionTask)),
                todosWorkbench = state.value.todosWorkbench.copy(
                    detailNeededTodoIds = setOf("t-act"),
                    detailByTodoId = mapOf("t-unv" to SpatialTodoDetailEntry(loading = false, loadedRevision = "")),
                ),
            )
            todosCoordinator.updateTodoDetails("t-unv", null, "Legit edit", expectedHubGen = 1L)
            runBlocking { withTimeout(5_000L) { patch2Entered.await() } }
            synchronized(lock) {
                parityCoordinator.applyParityResultLocked(
                    hubGen = 1L,
                    dashboardOrderSeq = 2L,
                    todos = listOf(freshUnv, actionTask),
                    todoDetailNeededIds = setOf("t-act"),
                    todoMutationStartSeqs = todosCoordinator.snapshotTodoMutationSeqsLocked(),
                )
            }
            patch2Gate.complete(Unit)
            awaitCondition { "t-unv" !in state.value.todosWorkbench.mutatingTodoIds }
            assertEquals("Legit edit", state.value.hubParity.todos.first { it.id == "t-unv" }.notes)
            assertEquals(1L, state.value.todosWorkbench.editSaveEpochsByTodoId["t-unv"])

            // Transient parity omission retains monotonic per-task edit save epoch.
            synchronized(lock) {
                parityCoordinator.applyParityResultLocked(
                    hubGen = 1L,
                    dashboardOrderSeq = 3L,
                    todos = listOf(actionTask),
                    todoDetailNeededIds = setOf("t-act"),
                    todoMutationStartSeqs = todosCoordinator.snapshotTodoMutationSeqsLocked(),
                )
            }
            assertEquals(1L, state.value.todosWorkbench.editSaveEpochsByTodoId["t-unv"])

            // 3. Answering an ask or dismissing a plan during a same-revision detail GET MUST NOT be resurrected!
            todosCoordinator.loadTodoDetail("t-act", force = false, expectedHubGen = 1L)
            runBlocking { withTimeout(5_000L) { actDetailEntered.await() } }
            parityCoordinator.answerTodoAsk("t-act", "2026-12-28T01:00:00Z", "Yes")
            awaitCondition { "t-act" !in state.value.mutatingTodoIds && state.value.hubParity.todos.first { it.id == "t-act" }.ask == null }
            parityCoordinator.resolveTodoPlan("plan-1", "t-act", start = false)
            awaitCondition { "t-act" !in state.value.mutatingTodoIds && state.value.hubParity.todos.first { it.id == "t-act" }.planId == null }
            actDetailGate.complete(Unit)
            awaitCondition { state.value.todosWorkbench.detailByTodoId["t-act"]?.loading == false }
            val settledAct = state.value.hubParity.todos.first { it.id == "t-act" }
            assertEquals("Hydrated action notes", settledAct.notes)
            assertNull(settledAct.ask)
            assertNull(settledAct.planId)
        } finally {
            synchronized(lock) { todosCoordinator.clearLocked() }
            scope.cancel()
        }
    }

    @Test
    fun staleDispatchAbortRejectedTitleReceiptAndPreHydration304ParityStaySafe() {
        val lock = Any()
        val scope = CoroutineScope(SupervisorJob() + Dispatchers.IO)
        val narrowUnv = Todo(id = "t-304", title = "Unversioned", notes = "", itemType = "task", updatedAt = null)
        val state = MutableStateFlow(
            SpatialUiState(
                hubParity = HubParitySnapshot(todos = listOf(narrowUnv)),
                todosWorkbench = SpatialTodosWorkbenchState(
                    detailNeededTodoIds = setOf("t-304"),
                ),
            ),
        )
        val saveEntered = kotlinx.coroutines.CompletableDeferred<Unit>()
        val saveGate = kotlinx.coroutines.CompletableDeferred<Unit>()
        val doneEntered = kotlinx.coroutines.CompletableDeferred<Unit>()
        val doneGate = kotlinx.coroutines.CompletableDeferred<Unit>()
        var apiHydrated = false
        var apiCacheVer = 1L
        var apiCachedNotes = ""
        var detailReads = 0
        var throwStaleOnNextPatch = false
        var rejectTitleReceipt = false
        var rejectPriorityReceipt = false
        var supersedePriorityAfterAccept = false
        val fakeApi = FakeTasksApi(
            onTodoNeedsDetail = { row -> row.id == "t-304" && (!apiHydrated || apiCachedNotes != row.notes) },
            onTodoCacheVersion = { id -> if (id == "t-304") apiCacheVer else 0L },
            onTodoDetail = { id ->
                detailReads++
                apiHydrated = true
                apiCacheVer++
                apiCachedNotes = "Server notes"
                Todo(id = id, title = "Unversioned", notes = "Server notes", itemType = "task", updatedAt = null)
            },
            onPatchTodoChecked = { id, title, notes, done, baseline ->
                if (done != null) {
                    doneEntered.complete(Unit)
                    withTimeout(5_000L) { doneGate.await() }
                    apiCacheVer++
                    return@FakeTasksApi persona.core.contracts.api.TodoWriteOutcome(
                        todo = Todo(
                            id = id,
                            title = state.value.hubParity.todos.first { it.id == id }.title,
                            notes = apiCachedNotes,
                            doneAt = if (done) "2026-12-28T05:00:00Z" else null,
                            itemType = "task",
                            updatedAt = null,
                        ),
                        accepted = true,
                    )
                }
                if (throwStaleOnNextPatch) {
                    throwStaleOnNextPatch = false
                    apiHydrated = false
                    throw persona.core.contracts.api.TodoDetailStaleException(id)
                }
                if (rejectTitleReceipt) {
                    rejectTitleReceipt = false
                    return@FakeTasksApi persona.core.contracts.api.TodoWriteOutcome(
                        todo = Todo(id = id, title = title.orEmpty(), notes = "", itemType = "task", updatedAt = null),
                        accepted = false,
                    )
                }
                assertEquals("Server notes", baseline?.notes)
                // Simulate HttpTasksApi committing the new notes & advancing cache version BEFORE coordinator lock!
                apiCacheVer++
                apiCachedNotes = notes.orEmpty()
                saveEntered.complete(Unit)
                withTimeout(5_000L) { saveGate.await() }
                persona.core.contracts.api.TodoWriteOutcome(
                    todo = Todo(id = id, title = title ?: "Unversioned", notes = notes.orEmpty(), itemType = "task", updatedAt = null),
                    accepted = true,
                )
            },
            onSetPriorityChecked = { id, prio ->
                val acceptedVer = if (rejectPriorityReceipt) 0L else ++apiCacheVer
                if (supersedePriorityAfterAccept) {
                    supersedePriorityAfterAccept = false
                    // Newer HTTP list advances cache past acceptedVer BEFORE coordinator acquires hubStorageLock!
                    apiCacheVer++
                }
                persona.core.contracts.api.TodoWriteOutcome(
                    todo = Todo(id = id, title = "Unversioned", priority = prio, itemType = "task", updatedAt = null),
                    accepted = !rejectPriorityReceipt,
                    committedCacheVersion = acceptedVer,
                )
            },
        )
        val todosCoordinator = SpatialTodosCoordinator(
            hubStorageLock = lock,
            state = state,
            defaultScope = scope,
            currentGenLocked = { 1L },
            activeScopeLocked = { scope },
            activeLiveConnectionLocked = { null },
            activeDemoHubLocked = { null },
            activeTasksApiLocked = { null },
            apiProvider = { fakeApi },
        )
        val parityCoordinator = SpatialParityCoordinator(
            hubStorageLock = lock,
            state = state,
            defaultScope = scope,
            currentGenLocked = { 1L },
            activeScopeLocked = { scope },
            activeLiveConnectionLocked = { null },
            activeDemoHubLocked = { null },
            activeChatTransportLocked = { null },
            activeInboxTransportLocked = { null },
            activeTasksApiLocked = { fakeApi },
            activeExtensionManagementLocked = { null },
            activeTokenLocked = { null },
            activeHubUrlLocked = { null },
            isCurrentHubGen = { it == 1L },
            isCurrentLiveConnection = { _, _ -> false },
            onSelectAssistantSession = { _, _, _ -> },
            onSnapshotTodoMutationSeqsLocked = { todosCoordinator.snapshotTodoMutationSeqsLocked() },
            onCurrentTodoMutationSeqLocked = { id -> todosCoordinator.currentTodoMutationSeqLocked(id) },
            onSnapshotTodoHydrationSeqsLocked = { todosCoordinator.snapshotTodoHydrationSeqsLocked() },
            onCurrentTodoHydrationSeqLocked = { id -> todosCoordinator.currentTodoHydrationSeqLocked(id) },
            onCurrentTodoHydratedCacheVersionLocked = { id -> todosCoordinator.currentTodoHydratedCacheVersionLocked(id) },
            onNoteTodoMutatedLocked = { id -> todosCoordinator.noteExternalTodoMutationLocked(id) },
            onCurrentTodoInvalidationGenLocked = { id -> todosCoordinator.currentTodoInvalidationGenLocked(id) },
            onInvalidateTodoDetailReadLocked = { id -> todosCoordinator.invalidateTodoDetailReadLocked(id) },
            onCancelSupersededDetailReadLocked = { id -> todosCoordinator.cancelSupersededDetailReadLocked(id) },
        )
        try {
            // 1. Parity captures pre-hydration narrow snapshot (ver=1, mutation & hydration seqs).
            val preHydrationMutSeqs = synchronized(lock) { todosCoordinator.snapshotTodoMutationSeqsLocked() }
            val preHydrationHydSeqs = synchronized(lock) { todosCoordinator.snapshotTodoHydrationSeqsLocked() }
            val preHydrationCacheVers = mapOf("t-304" to apiCacheVer)

            // 2. Detail hydrates t-304 ("Server notes", ver=2) while parity is still awaiting other requests.
            todosCoordinator.loadTodoDetail("t-304", force = false, expectedHubGen = 1L)
            awaitCondition { "t-304" !in state.value.todosWorkbench.detailNeededTodoIds && state.value.todosWorkbench.detailByTodoId["t-304"]?.loading == false }
            assertEquals("Server notes", state.value.hubParity.todos.single().notes)

            // 3. User saves notes -> HTTP cache commits "User edit" (ver=3, so todoNeedsDetail(prevRow) is NOW true!)
            // BEFORE coordinator lock; delayed pre-hydration 304 parity (ver=1) arrives right in that gap!
            // It MUST NOT invalidate the successful save!
            todosCoordinator.updateTodoDetails("t-304", null, "User edit", expectedHubGen = 1L)
            runBlocking { withTimeout(5_000L) { saveEntered.await() } }
            assertTrue(fakeApi.todoNeedsDetail(state.value.hubParity.todos.single()))
            synchronized(lock) {
                parityCoordinator.applyParityResultLocked(
                    hubGen = 1L,
                    dashboardOrderSeq = 1L,
                    todos = listOf(narrowUnv),
                    todoDetailNeededIds = setOf("t-304"),
                    todoMutationStartSeqs = preHydrationMutSeqs,
                    todoHydrationStartSeqs = preHydrationHydSeqs,
                    todoSnapshotCacheVersions = preHydrationCacheVers,
                )
            }
            assertEquals("Server notes", state.value.hubParity.todos.single().notes)
            assertFalse("t-304" in state.value.todosWorkbench.detailNeededTodoIds)

            saveGate.complete(Unit)
            awaitCondition { "t-304" !in state.value.todosWorkbench.mutatingTodoIds }
            assertEquals("User edit", state.value.hubParity.todos.single().notes)
            assertEquals(1L, state.value.todosWorkbench.editSaveEpochsByTodoId["t-304"])

            // 4. Rejected unversioned title-only PATCH & priority write (accepted=false) MUST NOT advance seq/epoch
            // or suppress a pending newer parity snapshot!
            val seqBeforeRejected = synchronized(lock) { todosCoordinator.snapshotTodoMutationSeqsLocked() }
            val hydBeforeRejected = synchronized(lock) { todosCoordinator.snapshotTodoHydrationSeqsLocked() }
            rejectTitleReceipt = true
            todosCoordinator.updateTodoDetails("t-304", "Stale title", null, expectedHubGen = 1L)
            awaitCondition { "t-304" !in state.value.todosWorkbench.mutatingTodoIds }
            assertEquals("Unversioned", state.value.hubParity.todos.single().title)
            assertEquals(1L, state.value.todosWorkbench.editSaveEpochsByTodoId["t-304"])

            rejectPriorityReceipt = true
            todosCoordinator.setTodoPriority("t-304", "high", expectedHubGen = 1L)
            awaitCondition { "t-304" !in state.value.todosWorkbench.mutatingTodoIds }
            assertNull(state.value.hubParity.todos.single().priority)
            rejectPriorityReceipt = false

            // Pending parity with newer remote title applies cleanly because mutation seq did not advance!
            val remoteRow = Todo(id = "t-304", title = "Remote title", notes = "", itemType = "task", updatedAt = null)
            apiHydrated = false
            apiCacheVer++
            synchronized(lock) {
                parityCoordinator.applyParityResultLocked(
                    hubGen = 1L,
                    dashboardOrderSeq = 2L,
                    todos = listOf(remoteRow),
                    todoDetailNeededIds = setOf("t-304"),
                    todoMutationStartSeqs = seqBeforeRejected,
                    todoHydrationStartSeqs = hydBeforeRejected,
                    todoSnapshotCacheVersions = mapOf("t-304" to apiCacheVer),
                )
            }
            assertEquals("Remote title", state.value.hubParity.todos.single().title)

            // 5. TodoDetailStaleException thrown atomically inside patchTodoChecked aborts cleanly and reloads detail!
            apiHydrated = true
            apiCachedNotes = ""
            state.value = state.value.copy(
                todosWorkbench = state.value.todosWorkbench.copy(
                    detailNeededTodoIds = emptySet(),
                    detailByTodoId = mapOf("t-304" to SpatialTodoDetailEntry(loading = false, loadedRevision = "")),
                ),
            )
            val readsBeforeAbort = detailReads
            throwStaleOnNextPatch = true
            todosCoordinator.updateTodoDetails("t-304", null, "Aborted write", expectedHubGen = 1L)
            awaitCondition {
                detailReads > readsBeforeAbort &&
                    "t-304" !in state.value.todosWorkbench.mutatingTodoIds &&
                    state.value.todosWorkbench.detailByTodoId["t-304"]?.loading == false
            }
            assertEquals(1L, state.value.todosWorkbench.editSaveEpochsByTodoId["t-304"])
            assertNull(state.value.todosWorkbench.feedback)
            assertEquals("Server notes", state.value.hubParity.todos.single().notes)

            // 6. Unchanged 304 parity during optimistic setTodoDone on an unversioned row MUST preserve the
            // optimistic Done state immediately (before doneGate) AND allow the accepted Done receipt to commit!
            val preDoneRow = state.value.hubParity.todos.single()
            parityCoordinator.setTodoDone("t-304", done = true)
            runBlocking { withTimeout(5_000L) { doneEntered.await() } }
            synchronized(lock) {
                parityCoordinator.applyParityResultLocked(
                    hubGen = 1L,
                    dashboardOrderSeq = 3L,
                    todos = listOf(preDoneRow),
                    todoDetailNeededIds = emptySet(),
                    todoMutationStartSeqs = todosCoordinator.snapshotTodoMutationSeqsLocked(),
                    todoHydrationStartSeqs = todosCoordinator.snapshotTodoHydrationSeqsLocked(),
                    todoSnapshotCacheVersions = mapOf("t-304" to apiCacheVer),
                )
            }
            // Optimistic Done checkbox stays checked across unchanged 304 before Done PATCH finishes!
            assertTrue(state.value.hubParity.todos.single().isDone)
            doneGate.complete(Unit)
            awaitCondition { "t-304" !in state.value.mutatingTodoIds }
            assertTrue(state.value.hubParity.todos.single().isDone)

            // 7. Unversioned non-notes receipt accepted at Vn then superseded to Vn+1 before coordinator lock
            // MUST be rejected (supersededAfterAccept) so it does not suppress a pending newer parity snapshot!
            val seqBeforeSupersede = synchronized(lock) { todosCoordinator.snapshotTodoMutationSeqsLocked() }
            val hydBeforeSupersede = synchronized(lock) { todosCoordinator.snapshotTodoHydrationSeqsLocked() }
            supersedePriorityAfterAccept = true
            todosCoordinator.setTodoPriority("t-304", "low", expectedHubGen = 1L)
            awaitCondition { "t-304" !in state.value.todosWorkbench.mutatingTodoIds }
            assertNull(state.value.hubParity.todos.single().priority)
            val newerRemoteAfterPriority = state.value.hubParity.todos.single().copy(title = "Post-priority remote")
            synchronized(lock) {
                parityCoordinator.applyParityResultLocked(
                    hubGen = 1L,
                    dashboardOrderSeq = 4L,
                    todos = listOf(newerRemoteAfterPriority),
                    todoDetailNeededIds = emptySet(),
                    todoMutationStartSeqs = seqBeforeSupersede,
                    todoHydrationStartSeqs = hydBeforeSupersede,
                    todoSnapshotCacheVersions = mapOf("t-304" to apiCacheVer),
                )
            }
            assertEquals("Post-priority remote", state.value.hubParity.todos.single().title)
        } finally {
            synchronized(lock) { todosCoordinator.clearLocked() }
            scope.cancel()
        }
    }
}
