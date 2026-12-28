package persona.spacepro.state

import java.time.DayOfWeek
import java.time.Instant
import java.time.LocalDate
import java.time.ZoneId
import kotlinx.coroutines.CancellationException
import kotlinx.coroutines.CoroutineScope
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.Job
import kotlinx.coroutines.flow.MutableStateFlow
import kotlinx.coroutines.flow.update
import kotlinx.coroutines.launch
import kotlinx.coroutines.withContext
import persona.core.contracts.Todo
import persona.core.contracts.TodoAsk
import persona.core.contracts.TodoDecision
import persona.core.contracts.TodoDecisionBatchItem
import persona.core.contracts.TodoDecisionBatchResult
import persona.core.contracts.api.RequestManager
import persona.core.contracts.api.TaskWatchUnsupportedException
import persona.core.contracts.api.TasksApi
import persona.core.contracts.api.TodoHistoryCursor
import persona.core.contracts.generated.TodoDecisionOption
import persona.core.contracts.generated.TodoWaitWatch
import persona.core.contracts.generated.TodoWaitWatchObservation
import persona.core.contracts.generated.TodoWaitWatchResult
import persona.core.demo.DemoHub
import persona.core.domain.ShareRedact
import persona.core.domain.tasks.BulkDuePresets
import persona.core.domain.tasks.PendingDecisionItem
import persona.core.domain.tasks.bulkDuePresets
import persona.core.domain.tasks.dueForDay
import persona.core.domain.tasks.hasFindingDrop
import persona.core.domain.tasks.pendingDecisionItems
import persona.core.hub.HubFailure
import persona.core.hub.OkHttpHubConnection

/**
 * Pure Kotlin helpers and stateful Demo fixtures for Wave 35 Deep Todos Workbench
 * (inline edit, priority, due dates, seen/undo, 2-step delete, Done history paging,
 * per-to-do decision logs, batch pending decisions, and parked-watch controls).
 */
object SpatialTodosModel {
    private val ISO_DATE_REGEX = Regex("""^\d{4}-\d{2}-\d{2}$""")
    private val ISO_DATE_TIME_PREFIX = Regex("""^(\d{4}-\d{2}-\d{2})T(\d{2}:\d{2})""")
    private val BEARER_TOKEN_REGEX = Regex("""(?i)\bBearer\s+\S+""")

    fun normalizePriority(raw: String?): String = when (raw?.trim()?.lowercase()) {
        "high" -> "high"
        "low" -> "low"
        else -> ""
    }

    internal fun revisionsMatch(a: String?, b: String?): Boolean {
        val left = a?.trim().orEmpty()
        val right = b?.trim().orEmpty()
        if (left == right) return true
        if (left.isEmpty() || right.isEmpty()) return false
        val leftInstant = persona.core.contracts.parseTime(left)
        val rightInstant = persona.core.contracts.parseTime(right)
        return leftInstant != null && rightInstant != null && leftInstant == rightInstant
    }

    internal fun nonBlankRevisionsMatch(a: String?, b: String?): Boolean =
        !a.isNullOrBlank() && !b.isNullOrBlank() && revisionsMatch(a, b)

    internal fun isOlderTodoRevision(candidateUpdatedAt: String?, currentUpdatedAt: String?): Boolean {
        val cur = currentUpdatedAt?.trim().orEmpty()
        if (cur.isEmpty()) return false
        val cand = candidateUpdatedAt?.trim().orEmpty()
        if (cand.isEmpty()) return true
        if (cand == cur) return false
        val candInstant = persona.core.contracts.parseTime(cand)
        val curInstant = persona.core.contracts.parseTime(cur)
        return if (candInstant != null && curInstant != null) {
            candInstant.isBefore(curInstant)
        } else {
            cand < cur
        }
    }

    internal fun isNewerTodoRevision(candidateUpdatedAt: String?, currentUpdatedAt: String?): Boolean =
        isOlderTodoRevision(currentUpdatedAt, candidateUpdatedAt)

    /** Strict calendar parser for `YYYY-MM-DD` (rejects impossible dates like `2026-02-31`). */
    fun parseIsoDateStrict(raw: String): LocalDate? {
        val trimmed = raw.trim()
        if (!ISO_DATE_REGEX.matches(trimmed)) return null
        return runCatching { LocalDate.parse(trimmed) }.getOrNull()
    }

    fun duePresets(
        now: Instant = Instant.now(),
        zone: ZoneId = ZoneId.systemDefault(),
        firstDayOfWeek: DayOfWeek = DayOfWeek.MONDAY,
    ): BulkDuePresets = bulkDuePresets(now = now, zone = zone, firstDayOfWeek = firstDayOfWeek)

    /** True for completed, non-cancelled to-dos that have not yet been acknowledged ("Just finished"). */
    fun isJustFinished(todo: Todo): Boolean =
        todo.isDone && !todo.isCancelled && todo.seenAt.isNullOrBlank()

    /** Active parked watch whose `park_at` can be echoed unchanged to `watch/check` and `watch/stop`. */
    fun activeWatch(todo: Todo): TodoWaitWatch? =
        todo.wait?.watch?.takeIf { !todo.isDone && it.parkAt.isNotBlank() && it.stopped != true }

    /**
     * Merges paginated older completed to-dos with the primary Done list without duplicating IDs
     * or letting a stale history copy overwrite a fresher row from the primary snapshot.
     */
    fun mergeDoneHistory(primaryDone: List<Todo>, historyTodos: List<Todo>): List<Todo> {
        if (historyTodos.isEmpty()) return primaryDone
        val seenIds = primaryDone.mapTo(HashSet(primaryDone.size + historyTodos.size)) { it.id }
        val extra = historyTodos
            .filter { it.isDone && seenIds.add(it.id) }
            .sortedByDescending { it.done?.toEpochMilli() ?: it.updated?.toEpochMilli() ?: Long.MIN_VALUE }
        return if (extra.isEmpty()) primaryDone else primaryDone + extra
    }

    /**
     * Projects the server's [serverCursors] through client-side per-manager paging [progressByManager]
     * so parity refreshes with the same start cursor preserve progress while closed-window shifts
     * (new [TodoHistoryCursor.cursor] from the server) automatically reset paging to avoid skipping rows.
     */
    fun effectiveClosedCursors(
        serverCursors: List<TodoHistoryCursor>,
        progressByManager: Map<String, SpatialHistoryCursorProgress>,
    ): List<TodoHistoryCursor> {
        if (serverCursors.isEmpty()) return emptyList()
        val result = ArrayList<TodoHistoryCursor>(serverCursors.size)
        val seenManagers = HashSet<String>(serverCursors.size)
        for (sc in serverCursors) {
            val mgrKey = sc.manager.orEmpty()
            if (!seenManagers.add(mgrKey)) continue
            val progress = progressByManager[mgrKey]
            if (progress != null && progress.serverAnchorCursor == sc.cursor) {
                progress.nextCursor?.let(result::add)
            } else {
                result.add(sc)
            }
        }
        return result
    }

    /** A blocked round can only resend its recorded answer, including a custom reply. */
    fun answerOptions(ask: TodoAsk): List<TodoDecisionOption> {
        val options = ask.options.orEmpty().filter { it.label.isNotBlank() }
        if (!ask.delivery.equals("blocked", ignoreCase = true)) return options
        val chosen = ask.chosen?.trim()?.takeIf(String::isNotEmpty) ?: return emptyList()
        return listOf(options.firstOrNull { it.label.trim() == chosen } ?: TodoDecisionOption(label = chosen))
    }

    /**
     * Batch-answerable pending decisions strictly excluding blocked rounds, irreversible/visible-to-others
     * confirmation asks, finding drops and execution-permission offers so high-impact decisions always stay individual.
     */
    fun batchableDecisions(todos: List<Todo>): List<PendingDecisionItem> =
        pendingDecisionItems(todos).filter { item ->
            !item.isBlocked &&
                !item.requiresConfirmation &&
                !item.ask.hasExecutionOffer &&
                !item.ask.hasFindingDrop &&
                item.options.isNotEmpty()
        }

    fun formatShortTimestamp(iso: String?): String? =
        iso?.let { ISO_DATE_TIME_PREFIX.find(it) }?.let { "${it.groupValues[1]} ${it.groupValues[2]}" }

    fun redactError(err: Throwable, languageTag: String): String {
        val raw = SpatialErrorFormatting.formatUserFacingError(err, languageTag)
        val withoutBearer = BEARER_TOKEN_REGEX.replace(raw, "Bearer [redacted]")
        val redacted = ShareRedact.stripHubCredentialsInText(withoutBearer).trim()
        return SpatialKnowledgeWriteModel.truncateSurrogateSafe(redacted, 320)
    }

    fun redactText(raw: String?): String? =
        raw?.trim()?.takeIf(String::isNotEmpty)?.let {
            val withoutBearer = BEARER_TOKEN_REGEX.replace(it, "Bearer [redacted]")
            SpatialKnowledgeWriteModel.truncateSurrogateSafe(
                ShareRedact.stripHubCredentialsInText(withoutBearer).trim(),
                240,
            )
        }

    /** Seeded Demo decision history for `demo-todo-1`. */
    fun demoDecisionsFor(todoId: String, now: Instant = Instant.now()): List<TodoDecision> =
        if (todoId == "demo-todo-1") {
            listOf(
                TodoDecision(
                    id = "demo-dec-1",
                    todoId = todoId,
                    question = "Keep backward-compatible JSON codec during rollout?",
                    choice = "Yes, keep dual-read for 2 releases",
                    reason = "Older headsets still send legacy payload keys.",
                    source = "manual",
                    createdAt = now.minusSeconds(7_200L).toString(),
                ),
            )
        } else {
            emptyList()
        }

    /** Seeded Demo older completed history page for `Load older completed to-dos`. */
    fun demoHistoryTodos(now: Instant = Instant.now()): List<Todo> = listOf(
        Todo(
            id = "demo-todo-hist-1",
            title = "Migrate PICO spatial window persistence schema",
            notes = "Verified atomic prefs writes across cold restarts.",
            doneAt = now.minusSeconds(3 * 86_400L).toString(),
            seenAt = now.minusSeconds(2 * 86_400L).toString(),
            createdAt = now.minusSeconds(5 * 86_400L).toString(),
            updatedAt = now.minusSeconds(3 * 86_400L).toString(),
        ),
        Todo(
            id = "demo-todo-hist-2",
            title = "Audit Dark Cloud Crystal button contrast ratios",
            notes = "Confirmed >= 4.5:1 across all workbench surfaces.",
            doneAt = now.minusSeconds(5 * 86_400L).toString(),
            seenAt = now.minusSeconds(4 * 86_400L).toString(),
            createdAt = now.minusSeconds(7 * 86_400L).toString(),
            updatedAt = now.minusSeconds(5 * 86_400L).toString(),
        ),
    )
}

/**
 * Coordinates Wave 35 Deep Todos Workbench operations (`TasksApi`) with strict `hubStorageLock`,
 * `hubGen`/connection/per-key sequence fencing, atomic `state.update`, `CancellationException`
 * propagation, `finally` busy-flag cleanup, and stateful Demo mode parity.
 */
internal class SpatialTodosCoordinator(
    private val hubStorageLock: Any,
    private val state: MutableStateFlow<SpatialUiState>,
    private val defaultScope: CoroutineScope,
    private val currentGenLocked: () -> Long,
    private val activeScopeLocked: () -> CoroutineScope?,
    private val activeLiveConnectionLocked: () -> OkHttpHubConnection?,
    private val activeDemoHubLocked: () -> DemoHub?,
    private val activeTasksApiLocked: () -> TasksApi?,
    private val onTodosChanged: (Long) -> Unit = {},
    private val onRelinquishOptimisticDoneLocked: (String) -> Unit = {},
    private val apiProvider: ((Long) -> TasksApi?)? = null,
    private val nowProvider: () -> Instant = Instant::now,
    private val zoneProvider: () -> ZoneId = ZoneId::systemDefault,
) {
    private var keyedOpSeq: Long = 0L
    private val todoMutationJobs = HashMap<String, Job>()
    private val todoMutationSeqs = HashMap<String, Long>()
    private val todoMutationCommitSeqs = HashMap<String, Long>()

    private val detailReadJobs = HashMap<String, Job>()
    private val detailReadSeqs = HashMap<String, Long>()
    private val detailInvalidationGens = HashMap<String, Long>()
    private val todoHydrationSeqs = HashMap<String, Long>()
    private val todoHydratedCacheVersions = HashMap<String, Long>()

    private var historyJob: Job? = null
    private var historySeq: Long = 0L

    private val decisionReadJobs = HashMap<String, Job>()
    private val decisionReadSeqs = HashMap<String, Long>()
    private val decisionWriteJobs = HashMap<String, Job>()
    private val decisionWriteSeqs = HashMap<String, Long>()

    private var batchJob: Job? = null
    private var batchSeq: Long = 0L

    // Stateful Demo overlays cleared on teardown.
    private val demoDecisionsByTodoId = HashMap<String, MutableList<TodoDecision>>()
    private var demoDecisionSeq: Int = 2

    /** Cancels all in-flight Todos workbench jobs and clears Demo overlays on hub teardown. */
    fun clearLocked() {
        keyedOpSeq++
        todoMutationJobs.values.forEach { it.cancel() }; todoMutationJobs.clear(); todoMutationSeqs.clear()
        todoMutationCommitSeqs.clear()
        detailReadJobs.values.forEach { it.cancel() }; detailReadJobs.clear(); detailReadSeqs.clear()
        detailInvalidationGens.clear()
        todoHydrationSeqs.clear()
        todoHydratedCacheVersions.clear()
        historyJob?.cancel(); historyJob = null; historySeq++
        decisionReadJobs.values.forEach { it.cancel() }; decisionReadJobs.clear(); decisionReadSeqs.clear()
        decisionWriteJobs.values.forEach { it.cancel() }; decisionWriteJobs.clear(); decisionWriteSeqs.clear()
        batchJob?.cancel(); batchJob = null; batchSeq++
        demoDecisionsByTodoId.clear()
        demoDecisionSeq = 2
    }

    private fun activeApiLocked(hubGen: Long): TasksApi? {
        apiProvider?.let { return it(hubGen) }
        return activeTasksApiLocked()
    }

    private fun isDemoLocked(): Boolean =
        activeDemoHubLocked() != null && activeLiveConnectionLocked() == null && apiProvider == null

    private fun isTodoBusyLocked(todoId: String): Boolean =
        todoId in state.value.todosWorkbench.mutatingTodoIds || todoId in state.value.mutatingTodoIds

    private fun findTodoLocked(todoId: String): Todo? =
        state.value.hubParity.todos.firstOrNull { it.id == todoId }
            ?: state.value.todosWorkbench.historyTodos.firstOrNull { it.id == todoId }

    fun dismissFeedback(expectedHubGen: Long? = null) {
        synchronized(hubStorageLock) {
            if (expectedHubGen != null && currentGenLocked() != expectedHubGen) return
            state.update { it.copy(todosWorkbench = it.todosWorkbench.copy(feedback = null)) }
        }
    }

    // ---- Per-To-do Edits: Title/Notes, Priority, Due Date/Clear, Seen/Undo, 2-Step Delete ----

    fun loadTodoDetail(todoId: String, force: Boolean = false, expectedHubGen: Long? = null) {
        val cleanId = todoId.trim()
        if (cleanId.isEmpty()) return
        val hubGen: Long
        val seq: Long
        val startMutCommitSeq: Long
        val startInvalidationGen: Long
        val existing: Todo
        val connection: OkHttpHubConnection?
        val isDemo: Boolean
        val scope: CoroutineScope
        val api: TasksApi?
        synchronized(hubStorageLock) {
            hubGen = currentGenLocked()
            if (expectedHubGen != null && hubGen != expectedHubGen) return
            existing = findTodoLocked(cleanId) ?: return
            val existingEntry = state.value.todosWorkbench.detailByTodoId[cleanId]
            if (existingEntry?.loading == true) return
            connection = activeLiveConnectionLocked()
            isDemo = isDemoLocked()
            scope = activeScopeLocked() ?: defaultScope
            api = if (isDemo) null else activeApiLocked(hubGen)
            if (isDemo) {
                state.update { current ->
                    current.copy(
                        todosWorkbench = current.todosWorkbench.copy(
                            detailNeededTodoIds = current.todosWorkbench.detailNeededTodoIds - cleanId,
                            detailByTodoId = current.todosWorkbench.detailByTodoId + (
                                cleanId to SpatialTodoDetailEntry(
                                    loading = false,
                                    loadedRevision = existing.updatedAt.orEmpty(),
                                    error = null,
                                )
                                ),
                        ),
                    )
                }
                return
            }
            val apiNeedsDetail = api != null && api.todoNeedsDetail(existing)
            val alreadyLoadedSameRev = existingEntry?.loadedRevision != null &&
                SpatialTodosModel.revisionsMatch(existingEntry.loadedRevision, existing.updatedAt) &&
                cleanId !in state.value.todosWorkbench.detailNeededTodoIds &&
                !apiNeedsDetail
            val needsDetail = force ||
                cleanId in state.value.todosWorkbench.detailNeededTodoIds ||
                apiNeedsDetail
            if (!needsDetail || (!force && alreadyLoadedSameRev)) {
                state.update { current ->
                    current.copy(
                        todosWorkbench = current.todosWorkbench.copy(
                            detailNeededTodoIds = current.todosWorkbench.detailNeededTodoIds - cleanId,
                            detailByTodoId = current.todosWorkbench.detailByTodoId + (
                                cleanId to SpatialTodoDetailEntry(
                                    loading = false,
                                    loadedRevision = existing.updatedAt.orEmpty(),
                                    error = null,
                                )
                                ),
                        ),
                    )
                }
                return
            }
            if (api == null) {
                state.update { current ->
                    current.copy(
                        todosWorkbench = current.todosWorkbench.copy(
                            detailNeededTodoIds = current.todosWorkbench.detailNeededTodoIds + cleanId,
                            detailByTodoId = current.todosWorkbench.detailByTodoId + (
                                cleanId to SpatialTodoDetailEntry(loading = false, error = "")
                                ),
                        ),
                    )
                }
                return
            }
            detailReadJobs.remove(cleanId)?.cancel()
            seq = ++keyedOpSeq
            detailReadSeqs[cleanId] = seq
            startMutCommitSeq = todoMutationCommitSeqs[cleanId] ?: 0L
            startInvalidationGen = detailInvalidationGens[cleanId] ?: 0L
            state.update { current ->
                current.copy(
                    todosWorkbench = current.todosWorkbench.copy(
                        detailNeededTodoIds = current.todosWorkbench.detailNeededTodoIds + cleanId,
                        detailByTodoId = current.todosWorkbench.detailByTodoId + (
                            cleanId to (existingEntry ?: SpatialTodoDetailEntry()).copy(loading = true, error = null)
                            ),
                    ),
                )
            }
        }

        val resolvedApi = api ?: return
        val job = scope.launch(Dispatchers.IO) {
            try {
                val res = runCatching { resolvedApi.todo(cleanId) }
                val err = res.exceptionOrNull()
                if (err is CancellationException) throw err
                synchronized(hubStorageLock) {
                    if (currentGenLocked() != hubGen || activeLiveConnectionLocked() !== connection || detailReadSeqs[cleanId] != seq) {
                        return@launch
                    }
                    detailReadJobs.remove(cleanId)
                    detailReadSeqs.remove(cleanId)
                    res.onSuccess { detail ->
                        if (detail == null) {
                            state.update { current ->
                                current.copy(
                                    todosWorkbench = current.todosWorkbench.copy(
                                        detailNeededTodoIds = current.todosWorkbench.detailNeededTodoIds + cleanId,
                                        detailByTodoId = current.todosWorkbench.detailByTodoId + (
                                            cleanId to SpatialTodoDetailEntry(loading = false, error = "")
                                            ),
                                    ),
                                )
                            }
                        } else {
                            val curRow = findTodoLocked(cleanId)
                            val invalidatedDuringLoad = (detail.updatedAt.isNullOrBlank() &&
                                (detailInvalidationGens[cleanId] ?: 0L) != startInvalidationGen) ||
                                resolvedApi.todoNeedsDetail(detail)
                            if (curRow == null) {
                                state.update { current ->
                                    current.copy(
                                        todosWorkbench = current.todosWorkbench.copy(
                                            detailNeededTodoIds = current.todosWorkbench.detailNeededTodoIds - cleanId,
                                            detailByTodoId = current.todosWorkbench.detailByTodoId - cleanId,
                                        ),
                                    )
                                }
                            } else if (SpatialTodosModel.isOlderTodoRevision(detail.updatedAt, curRow.updatedAt) || invalidatedDuringLoad) {
                                // Stale detail older than the row's current revision (or an unversioned detail
                                // invalidated mid-flight by a newer unversioned summary/receipt) must never
                                // downgrade the row or authorize a notes PATCH.
                                state.update { current ->
                                    val prevEntry = current.todosWorkbench.detailByTodoId[cleanId]
                                    val stillHydrated = prevEntry?.loadedRevision != null &&
                                        SpatialTodosModel.revisionsMatch(prevEntry.loadedRevision, curRow.updatedAt) &&
                                        cleanId !in current.todosWorkbench.detailNeededTodoIds
                                    current.copy(
                                        todosWorkbench = current.todosWorkbench.copy(
                                            detailNeededTodoIds = if (stillHydrated) {
                                                current.todosWorkbench.detailNeededTodoIds - cleanId
                                            } else {
                                                current.todosWorkbench.detailNeededTodoIds + cleanId
                                            },
                                            detailByTodoId = current.todosWorkbench.detailByTodoId + (
                                                cleanId to SpatialTodoDetailEntry(
                                                    loading = false,
                                                    loadedRevision = if (stillHydrated) prevEntry.loadedRevision else null,
                                                    error = if (stillHydrated) null else "",
                                                )
                                                ),
                                        ),
                                    )
                                }
                            } else {
                                val mutatedDuringLoad = (todoMutationCommitSeqs[cleanId] ?: 0L) != startMutCommitSeq
                                val sameRevision = SpatialTodosModel.revisionsMatch(detail.updatedAt, curRow.updatedAt)
                                var promotedHistory = false
                                state.update { current ->
                                    fun mergeRow(row: Todo): Todo = if (mutatedDuringLoad && sameRevision) {
                                        if (cleanId in current.todosWorkbench.detailNeededTodoIds ||
                                            current.todosWorkbench.detailByTodoId[cleanId]?.loadedRevision == null
                                        ) {
                                            row.copy(notes = detail.notes)
                                        } else {
                                            row
                                        }
                                    } else {
                                        detail
                                    }
                                    val inPrimary = current.hubParity.todos.any { it.id == cleanId }
                                    val inHistory = current.todosWorkbench.historyTodos.any { it.id == cleanId }
                                    val mergedForHistory = current.todosWorkbench.historyTodos.firstOrNull { it.id == cleanId }?.let(::mergeRow)
                                    val promoteHistoryActive = !inPrimary && inHistory && mergedForHistory != null && !mergedForHistory.isDone
                                    promotedHistory = promoteHistoryActive
                                    val nextPrimary = when {
                                        inPrimary -> current.hubParity.todos.map { if (it.id == cleanId) mergeRow(it) else it }
                                        promoteHistoryActive -> listOf(mergedForHistory) + current.hubParity.todos
                                        else -> current.hubParity.todos
                                    }
                                    val nextHistory = when {
                                        promoteHistoryActive -> current.todosWorkbench.historyTodos.filterNot { it.id == cleanId }
                                        inHistory -> current.todosWorkbench.historyTodos.map { if (it.id == cleanId) mergeRow(it) else it }
                                        else -> current.todosWorkbench.historyTodos
                                    }
                                    val mergedRev = (
                                        nextPrimary.firstOrNull { it.id == cleanId }
                                            ?: nextHistory.firstOrNull { it.id == cleanId }
                                            ?: detail
                                        ).updatedAt.orEmpty()
                                    current.copy(
                                        hubParity = current.hubParity.copy(todos = nextPrimary),
                                        todosWorkbench = current.todosWorkbench.copy(
                                            historyTodos = nextHistory,
                                            detailNeededTodoIds = current.todosWorkbench.detailNeededTodoIds - cleanId,
                                            detailByTodoId = current.todosWorkbench.detailByTodoId + (
                                                cleanId to SpatialTodoDetailEntry(
                                                    loading = false,
                                                    loadedRevision = mergedRev,
                                                    error = null,
                                                )
                                                ),
                                        ),
                                    )
                                }
                                todoHydrationSeqs[cleanId] = (todoHydrationSeqs[cleanId] ?: 0L) + 1L
                                val hydratedApiVer = resolvedApi.todoCacheVersion(cleanId)
                                if (hydratedApiVer > 0L) {
                                    todoHydratedCacheVersions[cleanId] = hydratedApiVer
                                }
                                if (promotedHistory) {
                                    todoMutationCommitSeqs[cleanId] = (todoMutationCommitSeqs[cleanId] ?: 0L) + 1L
                                }
                                if (SpatialTodosModel.isNewerTodoRevision(detail.updatedAt, curRow.updatedAt) ||
                                    detail.isDone != curRow.isDone
                                ) {
                                    onRelinquishOptimisticDoneLocked(cleanId)
                                }
                            }
                        }
                    }.onFailure { failure ->
                        state.update { current ->
                            current.copy(
                                todosWorkbench = current.todosWorkbench.copy(
                                    detailNeededTodoIds = current.todosWorkbench.detailNeededTodoIds + cleanId,
                                    detailByTodoId = current.todosWorkbench.detailByTodoId + (
                                        cleanId to SpatialTodoDetailEntry(
                                            loading = false,
                                            error = SpatialTodosModel.redactError(failure, current.selectedLanguageTag),
                                        )
                                        ),
                                ),
                            )
                        }
                    }
                }
            } finally {
                synchronized(hubStorageLock) {
                    if (currentGenLocked() == hubGen && activeLiveConnectionLocked() === connection && detailReadSeqs[cleanId] == seq) {
                        detailReadJobs.remove(cleanId)
                        detailReadSeqs.remove(cleanId)
                        val prev = state.value.todosWorkbench.detailByTodoId[cleanId]
                        if (prev?.loading == true) {
                            state.update { current ->
                                current.copy(
                                    todosWorkbench = current.todosWorkbench.copy(
                                        detailByTodoId = current.todosWorkbench.detailByTodoId + (
                                            cleanId to prev.copy(loading = false)
                                            ),
                                    ),
                                )
                            }
                        }
                    }
                }
            }
        }
        synchronized(hubStorageLock) {
            if (currentGenLocked() == hubGen && activeLiveConnectionLocked() === connection && detailReadSeqs[cleanId] == seq) {
                if (job.isActive) detailReadJobs[cleanId] = job
            } else {
                job.cancel()
            }
        }
    }

    fun updateTodoDetails(
        todoId: String,
        title: String?,
        notes: String?,
        expectedHubGen: Long? = null,
    ) {
        val cleanId = todoId.trim()
        val cleanTitle = title?.trim()
        val cleanNotes = notes?.trimEnd()
        if (cleanId.isEmpty() || cleanTitle?.isEmpty() == true || (cleanTitle == null && cleanNotes == null)) return
        runTodoUpdate(
            todoId = cleanId,
            expectedHubGen = expectedHubGen,
            notice = SpatialTodoNoticeKind.Saved,
            bumpEditEpoch = true,
            writtenNotes = cleanNotes,
            requireHydratedNotes = cleanNotes != null,
            demoTransform = { existing ->
                existing.copy(
                    title = cleanTitle ?: existing.title,
                    notes = cleanNotes ?: existing.notes,
                    updatedAt = nowProvider().toString(),
                )
            },
            liveCall = { api, cur ->
                api.patchTodoChecked(
                    id = cleanId,
                    title = cleanTitle,
                    notes = cleanNotes,
                    requireHydratedBaseline = if (cleanNotes != null) cur else null,
                )
            },
        )
    }

    fun setTodoPriority(
        todoId: String,
        priority: String,
        expectedHubGen: Long? = null,
    ) {
        val cleanId = todoId.trim()
        if (cleanId.isEmpty()) return
        val normalized = SpatialTodosModel.normalizePriority(priority)
        runTodoUpdate(
            todoId = cleanId,
            expectedHubGen = expectedHubGen,
            notice = SpatialTodoNoticeKind.PriorityUpdated,
            demoTransform = { existing ->
                existing.copy(
                    priority = normalized.ifEmpty { null },
                    updatedAt = nowProvider().toString(),
                )
            },
            liveCall = { api, _ -> api.setTodoPriorityChecked(cleanId, normalized) },
        )
    }

    fun setTodoDueDay(
        todoId: String,
        day: LocalDate,
        expectedHubGen: Long? = null,
    ) {
        val cleanId = todoId.trim()
        if (cleanId.isEmpty()) return
        val zone = zoneProvider()
        runTodoUpdate(
            todoId = cleanId,
            expectedHubGen = expectedHubGen,
            notice = SpatialTodoNoticeKind.DueUpdated,
            demoTransform = { existing ->
                existing.withDue(existing.dueForDay(day, zone)).copy(updatedAt = nowProvider().toString())
            },
            liveCall = { api, existing ->
                api.setTodoDueChecked(cleanId, existing.dueForDay(day, zone))
            },
        )
    }

    fun clearTodoDue(
        todoId: String,
        expectedHubGen: Long? = null,
    ) {
        val cleanId = todoId.trim()
        if (cleanId.isEmpty()) return
        runTodoUpdate(
            todoId = cleanId,
            expectedHubGen = expectedHubGen,
            notice = SpatialTodoNoticeKind.DueCleared,
            demoTransform = { existing -> existing.withoutDue().copy(updatedAt = nowProvider().toString()) },
            liveCall = { api, _ -> api.clearTodoDueChecked(cleanId) },
        )
    }

    fun setTodoSeen(
        todoId: String,
        seen: Boolean,
        expectedHubGen: Long? = null,
    ) {
        val cleanId = todoId.trim()
        if (cleanId.isEmpty()) return
        runTodoUpdate(
            todoId = cleanId,
            expectedHubGen = expectedHubGen,
            notice = SpatialTodoNoticeKind.SeenUpdated,
            demoTransform = { existing ->
                existing.copy(
                    seenAt = if (seen) nowProvider().toString() else null,
                    updatedAt = nowProvider().toString(),
                )
            },
            liveCall = { api, _ -> api.setTodoSeenChecked(cleanId, seen) },
        )
    }

    private fun isNotesStaleOrUnknownLocked(todoId: String, row: Todo, api: TasksApi?): Boolean =
        todoId in state.value.todosWorkbench.detailNeededTodoIds ||
            (api != null && api.todoNeedsDetail(row))

    private fun runTodoUpdate(
        todoId: String,
        expectedHubGen: Long?,
        notice: SpatialTodoNoticeKind,
        bumpEditEpoch: Boolean = false,
        writtenNotes: String? = null,
        requireHydratedNotes: Boolean = false,
        demoTransform: (Todo) -> Todo,
        liveCall: suspend (TasksApi, Todo) -> persona.core.contracts.api.TodoWriteOutcome,
    ) {
        val hubGen: Long
        var seq = 0L
        var startInvalidationGen = 0L
        val existing: Todo
        val connection: OkHttpHubConnection?
        val isDemo: Boolean
        val scope: CoroutineScope
        val api: TasksApi?
        var triggerDetailLoad = false
        synchronized(hubStorageLock) {
            hubGen = currentGenLocked()
            if (expectedHubGen != null && hubGen != expectedHubGen) return
            if (isTodoBusyLocked(todoId)) return
            existing = findTodoLocked(todoId) ?: return
            connection = activeLiveConnectionLocked()
            isDemo = isDemoLocked()
            scope = activeScopeLocked() ?: defaultScope
            api = if (isDemo) null else activeApiLocked(hubGen)
            // Atomically validate notes freshness under hubStorageLock immediately before scheduling PATCH.
            if (requireHydratedNotes && !isDemo) {
                val apiNeedsDetail = api != null && api.todoNeedsDetail(existing)
                if (isNotesStaleOrUnknownLocked(todoId, existing, api)) {
                    triggerDetailLoad = true
                    state.update { current ->
                        val prevEntry = current.todosWorkbench.detailByTodoId[todoId]
                        val nextDetailById = if (prevEntry?.loadedRevision != null &&
                            (apiNeedsDetail || !SpatialTodosModel.revisionsMatch(prevEntry.loadedRevision, existing.updatedAt))
                        ) {
                            current.todosWorkbench.detailByTodoId + (todoId to prevEntry.copy(loadedRevision = null))
                        } else {
                            current.todosWorkbench.detailByTodoId
                        }
                        current.copy(
                            todosWorkbench = current.todosWorkbench.copy(
                                detailNeededTodoIds = current.todosWorkbench.detailNeededTodoIds + todoId,
                                detailByTodoId = nextDetailById,
                            ),
                        )
                    }
                }
            }
            if (!triggerDetailLoad) {
                seq = ++keyedOpSeq
                todoMutationSeqs[todoId] = seq
                startInvalidationGen = detailInvalidationGens[todoId] ?: 0L
                state.update { current ->
                    current.copy(
                        todosWorkbench = current.todosWorkbench.copy(
                            mutatingTodoIds = current.todosWorkbench.mutatingTodoIds + todoId,
                            feedback = null,
                        ),
                    )
                }
            }
        }
        if (triggerDetailLoad) {
            loadTodoDetail(todoId, force = false, expectedHubGen = expectedHubGen)
            return
        }

        if (isDemo) {
            synchronized(hubStorageLock) {
                if (currentGenLocked() != hubGen || todoMutationSeqs[todoId] != seq) return
                todoMutationSeqs.remove(todoId)
                val updated = demoTransform(existing)
                applyUpdatedTodoLocked(todoId, updated, notice, bumpEditEpoch, writtenNotes = writtenNotes, api = null)
            }
            return
        }

        if (api == null) {
            synchronized(hubStorageLock) {
                if (currentGenLocked() == hubGen && todoMutationSeqs[todoId] == seq) {
                    todoMutationSeqs.remove(todoId)
                    state.update {
                        it.copy(todosWorkbench = it.todosWorkbench.copy(mutatingTodoIds = it.todosWorkbench.mutatingTodoIds - todoId))
                    }
                }
            }
            return
        }

        val job = scope.launch(Dispatchers.IO) {
            try {
                var dispatchBaseline = existing
                if (requireHydratedNotes) {
                    var abortWorker = false
                    var triggerRefresh = false
                    synchronized(hubStorageLock) {
                        if (currentGenLocked() != hubGen || activeLiveConnectionLocked() !== connection || todoMutationSeqs[todoId] != seq) {
                            return@launch
                        }
                        val curRow = findTodoLocked(todoId)
                        if (curRow != null) {
                            dispatchBaseline = curRow
                        }
                        val invalidatedBeforeDispatch = curRow == null ||
                            !SpatialTodosModel.revisionsMatch(curRow.updatedAt, existing.updatedAt) ||
                            (curRow.updatedAt.isNullOrBlank() && (detailInvalidationGens[todoId] ?: 0L) != startInvalidationGen) ||
                            isNotesStaleOrUnknownLocked(todoId, curRow, api)
                        if (invalidatedBeforeDispatch) {
                            todoMutationJobs.remove(todoId)
                            todoMutationSeqs.remove(todoId)
                            abortWorker = true
                            triggerRefresh = curRow != null
                            state.update { current ->
                                val prevEntry = current.todosWorkbench.detailByTodoId[todoId]
                                val nextDetailById = if (curRow != null && prevEntry?.loadedRevision != null &&
                                    (api.todoNeedsDetail(curRow) || !SpatialTodosModel.revisionsMatch(prevEntry.loadedRevision, curRow.updatedAt))
                                ) {
                                    current.todosWorkbench.detailByTodoId + (todoId to prevEntry.copy(loadedRevision = null))
                                } else {
                                    current.todosWorkbench.detailByTodoId
                                }
                                current.copy(
                                    todosWorkbench = current.todosWorkbench.copy(
                                        mutatingTodoIds = current.todosWorkbench.mutatingTodoIds - todoId,
                                        detailNeededTodoIds = if (curRow != null) {
                                            current.todosWorkbench.detailNeededTodoIds + todoId
                                        } else {
                                            current.todosWorkbench.detailNeededTodoIds
                                        },
                                        detailByTodoId = nextDetailById,
                                    ),
                                )
                            }
                        }
                    }
                    if (abortWorker) {
                        if (triggerRefresh) {
                            loadTodoDetail(todoId, force = false, expectedHubGen = hubGen)
                        }
                        return@launch
                    }
                }
                val res = runCatching { liveCall(api, dispatchBaseline) }
                val err = res.exceptionOrNull()
                if (err is CancellationException) throw err
                var reloadAfterStaleDispatch = false
                synchronized(hubStorageLock) {
                    if (currentGenLocked() != hubGen || activeLiveConnectionLocked() !== connection || todoMutationSeqs[todoId] != seq) {
                        return@launch
                    }
                    todoMutationJobs.remove(todoId)
                    todoMutationSeqs.remove(todoId)
                    if (err is persona.core.contracts.api.TodoDetailStaleException) {
                        val curRow = findTodoLocked(todoId)
                        reloadAfterStaleDispatch = curRow != null
                        state.update { current ->
                            val prevEntry = current.todosWorkbench.detailByTodoId[todoId]
                            val nextDetailById = if (curRow != null && prevEntry?.loadedRevision != null) {
                                current.todosWorkbench.detailByTodoId + (todoId to prevEntry.copy(loadedRevision = null))
                            } else {
                                current.todosWorkbench.detailByTodoId
                            }
                            current.copy(
                                todosWorkbench = current.todosWorkbench.copy(
                                    mutatingTodoIds = current.todosWorkbench.mutatingTodoIds - todoId,
                                    detailNeededTodoIds = if (curRow != null) {
                                        current.todosWorkbench.detailNeededTodoIds + todoId
                                    } else {
                                        current.todosWorkbench.detailNeededTodoIds
                                    },
                                    detailByTodoId = nextDetailById,
                                ),
                            )
                        }
                    } else res.onSuccess { outcome ->
                        applyUpdatedTodoLocked(
                            todoId = todoId,
                            updated = outcome.todo,
                            notice = notice,
                            bumpEditEpoch = bumpEditEpoch,
                            writtenNotes = writtenNotes,
                            api = api,
                            startInvalidationGen = startInvalidationGen,
                            receiptAccepted = outcome.accepted,
                            committedCacheVersion = outcome.committedCacheVersion,
                        )
                    }.onFailure { failure ->
                        val unsupported = isRouteUnsupported(failure)
                        state.update { current ->
                            current.copy(
                                todosWorkbench = current.todosWorkbench.copy(
                                    mutatingTodoIds = current.todosWorkbench.mutatingTodoIds - todoId,
                                    feedback = SpatialTodoFeedback(
                                        noticeKind = if (unsupported) SpatialTodoNoticeKind.Unsupported else null,
                                        detail = if (unsupported) null else SpatialTodosModel.redactError(failure, current.selectedLanguageTag),
                                        isError = true,
                                    ),
                                ),
                            )
                        }
                    }
                }
                if (reloadAfterStaleDispatch) {
                    loadTodoDetail(todoId, force = false, expectedHubGen = hubGen)
                }
            } finally {
                synchronized(hubStorageLock) {
                    if (currentGenLocked() == hubGen && activeLiveConnectionLocked() === connection && todoMutationSeqs[todoId] == seq) {
                        todoMutationJobs.remove(todoId)
                        todoMutationSeqs.remove(todoId)
                        if (todoId in state.value.todosWorkbench.mutatingTodoIds) {
                            state.update {
                                it.copy(todosWorkbench = it.todosWorkbench.copy(mutatingTodoIds = it.todosWorkbench.mutatingTodoIds - todoId))
                            }
                        }
                    }
                }
            }
        }
        synchronized(hubStorageLock) {
            if (currentGenLocked() == hubGen && activeLiveConnectionLocked() === connection && todoMutationSeqs[todoId] == seq) {
                if (job.isActive) todoMutationJobs[todoId] = job
            } else {
                job.cancel()
            }
        }
    }

    fun deleteTodo(todoId: String, expectedHubGen: Long? = null) {
        val cleanId = todoId.trim()
        if (cleanId.isEmpty()) return
        val hubGen: Long
        val seq: Long
        val connection: OkHttpHubConnection?
        val isDemo: Boolean
        val scope: CoroutineScope
        val api: TasksApi?
        synchronized(hubStorageLock) {
            hubGen = currentGenLocked()
            if (expectedHubGen != null && hubGen != expectedHubGen) return
            if (isTodoBusyLocked(cleanId)) return
            if (findTodoLocked(cleanId) == null) return
            connection = activeLiveConnectionLocked()
            isDemo = isDemoLocked()
            scope = activeScopeLocked() ?: defaultScope
            api = if (isDemo) null else activeApiLocked(hubGen)
            seq = ++keyedOpSeq
            todoMutationSeqs[cleanId] = seq
            state.update { current ->
                current.copy(
                    todosWorkbench = current.todosWorkbench.copy(
                        mutatingTodoIds = current.todosWorkbench.mutatingTodoIds + cleanId,
                        feedback = null,
                    ),
                )
            }
        }

        if (isDemo) {
            synchronized(hubStorageLock) {
                if (currentGenLocked() != hubGen || todoMutationSeqs[cleanId] != seq) return
                todoMutationSeqs.remove(cleanId)
                demoDecisionsByTodoId.remove(cleanId)
                applyDeletedTodoLocked(cleanId)
            }
            return
        }

        if (api == null) {
            synchronized(hubStorageLock) {
                if (currentGenLocked() == hubGen && todoMutationSeqs[cleanId] == seq) {
                    todoMutationSeqs.remove(cleanId)
                    state.update {
                        it.copy(todosWorkbench = it.todosWorkbench.copy(mutatingTodoIds = it.todosWorkbench.mutatingTodoIds - cleanId))
                    }
                }
            }
            return
        }

        val job = scope.launch(Dispatchers.IO) {
            try {
                val res = runCatching { api.deleteTodo(cleanId) }
                val err = res.exceptionOrNull()
                if (err is CancellationException) throw err
                synchronized(hubStorageLock) {
                    if (currentGenLocked() != hubGen || activeLiveConnectionLocked() !== connection || todoMutationSeqs[cleanId] != seq) {
                        return@launch
                    }
                    todoMutationJobs.remove(cleanId)
                    todoMutationSeqs.remove(cleanId)
                    res.onSuccess {
                        applyDeletedTodoLocked(cleanId)
                    }.onFailure { failure ->
                        state.update { current ->
                            current.copy(
                                todosWorkbench = current.todosWorkbench.copy(
                                    mutatingTodoIds = current.todosWorkbench.mutatingTodoIds - cleanId,
                                    feedback = SpatialTodoFeedback(
                                        detail = SpatialTodosModel.redactError(failure, current.selectedLanguageTag),
                                        isError = true,
                                    ),
                                ),
                            )
                        }
                    }
                }
            } finally {
                synchronized(hubStorageLock) {
                    if (currentGenLocked() == hubGen && activeLiveConnectionLocked() === connection && todoMutationSeqs[cleanId] == seq) {
                        todoMutationJobs.remove(cleanId)
                        todoMutationSeqs.remove(cleanId)
                        if (cleanId in state.value.todosWorkbench.mutatingTodoIds) {
                            state.update {
                                it.copy(todosWorkbench = it.todosWorkbench.copy(mutatingTodoIds = it.todosWorkbench.mutatingTodoIds - cleanId))
                            }
                        }
                    }
                }
            }
        }
        synchronized(hubStorageLock) {
            if (currentGenLocked() == hubGen && activeLiveConnectionLocked() === connection && todoMutationSeqs[cleanId] == seq) {
                if (job.isActive) todoMutationJobs[cleanId] = job
            } else {
                job.cancel()
            }
        }
    }

    // ---- Paginated Older Completed History (`todoHistory`) ----

    fun loadMoreDoneHistory(expectedHubGen: Long? = null) {
        val hubGen: Long
        val seq: Long
        val cursor: TodoHistoryCursor
        val serverAnchorCursor: String
        val startMutSeqs: Map<String, Long>
        val connection: OkHttpHubConnection?
        val isDemo: Boolean
        val scope: CoroutineScope
        val api: TasksApi?
        synchronized(hubStorageLock) {
            hubGen = currentGenLocked()
            if (expectedHubGen != null && hubGen != expectedHubGen) return
            if (state.value.todosWorkbench.historyLoading || historyJob?.isActive == true) return
            val serverCursors = state.value.hubParity.todoClosedCursors
            cursor = SpatialTodosModel.effectiveClosedCursors(
                serverCursors,
                state.value.todosWorkbench.historyCursorProgress,
            ).firstOrNull() ?: return
            serverAnchorCursor = serverCursors
                .firstOrNull { it.manager.orEmpty() == cursor.manager.orEmpty() }
                ?.cursor ?: cursor.cursor
            startMutSeqs = snapshotTodoMutationSeqsLocked()
            connection = activeLiveConnectionLocked()
            isDemo = isDemoLocked()
            scope = activeScopeLocked() ?: defaultScope
            api = if (isDemo) null else activeApiLocked(hubGen)
            historyJob?.cancel()
            seq = ++historySeq
            state.update {
                it.copy(
                    todosWorkbench = it.todosWorkbench.copy(
                        historyLoading = true,
                        historyError = null,
                    ),
                )
            }
        }

        if (isDemo) {
            synchronized(hubStorageLock) {
                if (currentGenLocked() != hubGen || historySeq != seq) return
                val demoOlder = SpatialTodosModel.demoHistoryTodos(nowProvider())
                applyHistoryPageLocked(cursor, serverAnchorCursor, demoOlder, nextCursor = null)
            }
            return
        }

        if (api == null) {
            synchronized(hubStorageLock) {
                if (currentGenLocked() == hubGen && historySeq == seq) {
                    state.update { it.copy(todosWorkbench = it.todosWorkbench.copy(historyLoading = false)) }
                }
            }
            return
        }

        val job = scope.launch(Dispatchers.IO) {
            try {
                val res = runCatching { api.todoHistory(cursor) }
                val err = res.exceptionOrNull()
                if (err is CancellationException) throw err
                synchronized(hubStorageLock) {
                    if (currentGenLocked() != hubGen || activeLiveConnectionLocked() !== connection || historySeq != seq) {
                        return@launch
                    }
                    historyJob = null
                    res.onSuccess { page ->
                        val pageDetailNeeded = page.todos.filter { api.todoNeedsDetail(it) }.mapTo(HashSet()) { it.id }
                        applyHistoryPageLocked(
                            consumedCursor = cursor,
                            serverAnchorCursor = serverAnchorCursor,
                            pageTodos = page.todos,
                            nextCursor = page.nextCursor,
                            detailNeededIds = pageDetailNeeded,
                            startMutSeqs = startMutSeqs,
                        )
                    }.onFailure { failure ->
                        state.update { current ->
                            current.copy(
                                todosWorkbench = current.todosWorkbench.copy(
                                    historyLoading = false,
                                    historyError = SpatialTodosModel.redactError(failure, current.selectedLanguageTag),
                                ),
                            )
                        }
                    }
                }
            } finally {
                synchronized(hubStorageLock) {
                    if (currentGenLocked() == hubGen && activeLiveConnectionLocked() === connection && historySeq == seq) {
                        historyJob = null
                        if (state.value.todosWorkbench.historyLoading) {
                            state.update { it.copy(todosWorkbench = it.todosWorkbench.copy(historyLoading = false)) }
                        }
                    }
                }
            }
        }
        synchronized(hubStorageLock) {
            if (currentGenLocked() == hubGen && activeLiveConnectionLocked() === connection && historySeq == seq) {
                if (job.isActive) historyJob = job
            } else {
                job.cancel()
            }
        }
    }

    // ---- Per-To-do Decision Log & Manual Decision Recording (`todoDecisions`, `addTodoDecision`) ----

    fun loadTodoDecisions(todoId: String, force: Boolean = false, expectedHubGen: Long? = null) {
        val cleanId = todoId.trim()
        if (cleanId.isEmpty()) return
        val hubGen: Long
        val seq: Long
        val connection: OkHttpHubConnection?
        val isDemo: Boolean
        val scope: CoroutineScope
        val api: TasksApi?
        synchronized(hubStorageLock) {
            hubGen = currentGenLocked()
            if (expectedHubGen != null && hubGen != expectedHubGen) return
            val existing = state.value.todosWorkbench.decisionsByTodoId[cleanId]
            if (existing?.loading == true || existing?.adding == true) return
            if (!force && existing?.loaded == true) return
            connection = activeLiveConnectionLocked()
            isDemo = isDemoLocked()
            scope = activeScopeLocked() ?: defaultScope
            api = if (isDemo) null else activeApiLocked(hubGen)
            decisionReadJobs.remove(cleanId)?.cancel()
            seq = ++keyedOpSeq
            decisionReadSeqs[cleanId] = seq
            val nextEntry = (existing ?: SpatialTodoDecisionsEntry()).copy(loading = true, error = null)
            state.update { current ->
                current.copy(
                    todosWorkbench = current.todosWorkbench.copy(
                        decisionsByTodoId = current.todosWorkbench.decisionsByTodoId + (cleanId to nextEntry),
                    ),
                )
            }
        }

        if (isDemo) {
            synchronized(hubStorageLock) {
                if (currentGenLocked() != hubGen || decisionReadSeqs[cleanId] != seq) return
                decisionReadSeqs.remove(cleanId)
                val list = demoDecisionsByTodoId.getOrPut(cleanId) {
                    SpatialTodosModel.demoDecisionsFor(cleanId, nowProvider()).toMutableList()
                }.toList()
                state.update { current ->
                    val prev = current.todosWorkbench.decisionsByTodoId[cleanId] ?: SpatialTodoDecisionsEntry()
                    current.copy(
                        todosWorkbench = current.todosWorkbench.copy(
                            decisionsByTodoId = current.todosWorkbench.decisionsByTodoId + (
                                cleanId to prev.copy(loading = false, loaded = true, supported = true, items = list, error = null)
                                ),
                        ),
                    )
                }
            }
            return
        }

        if (api == null) {
            synchronized(hubStorageLock) {
                if (currentGenLocked() == hubGen && decisionReadSeqs[cleanId] == seq) {
                    decisionReadSeqs.remove(cleanId)
                    clearDecisionLoadingLocked(cleanId)
                }
            }
            return
        }

        val job = scope.launch(Dispatchers.IO) {
            try {
                val res = runCatching { api.todoDecisions(cleanId) }
                val err = res.exceptionOrNull()
                if (err is CancellationException) throw err
                synchronized(hubStorageLock) {
                    if (currentGenLocked() != hubGen || activeLiveConnectionLocked() !== connection || decisionReadSeqs[cleanId] != seq) {
                        return@launch
                    }
                    decisionReadJobs.remove(cleanId)
                    decisionReadSeqs.remove(cleanId)
                    res.onSuccess { list ->
                        state.update { current ->
                            val prev = current.todosWorkbench.decisionsByTodoId[cleanId] ?: SpatialTodoDecisionsEntry()
                            current.copy(
                                todosWorkbench = current.todosWorkbench.copy(
                                    decisionsByTodoId = current.todosWorkbench.decisionsByTodoId + (
                                        cleanId to prev.copy(loading = false, loaded = true, supported = true, items = list, error = null)
                                        ),
                                ),
                            )
                        }
                    }.onFailure { failure ->
                        val unsupported = isRouteUnsupported(failure)
                        state.update { current ->
                            val prev = current.todosWorkbench.decisionsByTodoId[cleanId] ?: SpatialTodoDecisionsEntry()
                            val next = if (unsupported) {
                                prev.copy(loading = false, loaded = true, supported = false, error = null)
                            } else {
                                prev.copy(
                                    loading = false,
                                    error = SpatialTodosModel.redactError(failure, current.selectedLanguageTag),
                                )
                            }
                            current.copy(
                                todosWorkbench = current.todosWorkbench.copy(
                                    decisionsByTodoId = current.todosWorkbench.decisionsByTodoId + (cleanId to next),
                                ),
                            )
                        }
                    }
                }
            } finally {
                synchronized(hubStorageLock) {
                    if (currentGenLocked() == hubGen && activeLiveConnectionLocked() === connection && decisionReadSeqs[cleanId] == seq) {
                        decisionReadJobs.remove(cleanId)
                        decisionReadSeqs.remove(cleanId)
                        clearDecisionLoadingLocked(cleanId)
                    }
                }
            }
        }
        synchronized(hubStorageLock) {
            if (currentGenLocked() == hubGen && activeLiveConnectionLocked() === connection && decisionReadSeqs[cleanId] == seq) {
                if (job.isActive) decisionReadJobs[cleanId] = job
            } else {
                job.cancel()
            }
        }
    }

    fun addTodoDecision(
        todoId: String,
        question: String,
        choice: String,
        reason: String = "",
        supersedesId: String = "",
        expectedHubGen: Long? = null,
    ) {
        val cleanId = todoId.trim()
        val cleanQ = question.trim()
        val cleanChoice = choice.trim()
        val cleanReason = reason.trim()
        val cleanSupersedes = supersedesId.trim()
        if (cleanId.isEmpty() || cleanQ.isEmpty() || cleanChoice.isEmpty()) return
        val hubGen: Long
        val seq: Long
        val connection: OkHttpHubConnection?
        val isDemo: Boolean
        val scope: CoroutineScope
        val api: TasksApi?
        synchronized(hubStorageLock) {
            hubGen = currentGenLocked()
            if (expectedHubGen != null && hubGen != expectedHubGen) return
            val existing = state.value.todosWorkbench.decisionsByTodoId[cleanId]
            if (existing?.adding == true) return
            connection = activeLiveConnectionLocked()
            isDemo = isDemoLocked()
            scope = activeScopeLocked() ?: defaultScope
            api = if (isDemo) null else activeApiLocked(hubGen)
            // Cancel any in-flight read and clear loading atomically so a stale read never overwrites the new write.
            decisionReadJobs.remove(cleanId)?.cancel()
            decisionReadSeqs.remove(cleanId)
            decisionWriteJobs.remove(cleanId)?.cancel()
            seq = ++keyedOpSeq
            decisionWriteSeqs[cleanId] = seq
            val nextEntry = (existing ?: SpatialTodoDecisionsEntry()).copy(loading = false, adding = true, error = null)
            state.update { current ->
                current.copy(
                    todosWorkbench = current.todosWorkbench.copy(
                        decisionsByTodoId = current.todosWorkbench.decisionsByTodoId + (cleanId to nextEntry),
                        feedback = null,
                    ),
                )
            }
        }

        if (isDemo) {
            synchronized(hubStorageLock) {
                if (currentGenLocked() != hubGen || decisionWriteSeqs[cleanId] != seq) return
                decisionWriteSeqs.remove(cleanId)
                val created = TodoDecision(
                    id = "demo-dec-${demoDecisionSeq++}",
                    todoId = cleanId,
                    question = cleanQ,
                    choice = cleanChoice,
                    reason = cleanReason,
                    source = "manual",
                    supersedesId = cleanSupersedes,
                    createdAt = nowProvider().toString(),
                )
                val list = demoDecisionsByTodoId.getOrPut(cleanId) {
                    SpatialTodosModel.demoDecisionsFor(cleanId, nowProvider()).toMutableList()
                }
                if (cleanSupersedes.isNotEmpty()) {
                    for (i in list.indices) {
                        if (list[i].id == cleanSupersedes) {
                            list[i] = list[i].copy(supersededBy = created.id)
                        }
                    }
                }
                list += created
                applyAddedDecisionLocked(
                    todoId = cleanId,
                    created = created,
                    supersedesId = cleanSupersedes,
                    markLoaded = true,
                    overrideItems = list.toList(),
                )
            }
            return
        }

        if (api == null) {
            synchronized(hubStorageLock) {
                if (currentGenLocked() == hubGen && decisionWriteSeqs[cleanId] == seq) {
                    decisionWriteSeqs.remove(cleanId)
                    clearDecisionAddingLocked(cleanId)
                }
            }
            return
        }

        val job = scope.launch(Dispatchers.IO) {
            var needsHydration = false
            try {
                val res = runCatching { api.addTodoDecision(cleanId, cleanQ, cleanChoice, cleanReason, cleanSupersedes) }
                val err = res.exceptionOrNull()
                if (err is CancellationException) throw err
                synchronized(hubStorageLock) {
                    if (currentGenLocked() != hubGen || activeLiveConnectionLocked() !== connection || decisionWriteSeqs[cleanId] != seq) {
                        return@launch
                    }
                    decisionWriteJobs.remove(cleanId)
                    decisionWriteSeqs.remove(cleanId)
                    res.onSuccess { created ->
                        val wasLoaded = state.value.todosWorkbench.decisionsByTodoId[cleanId]?.loaded == true
                        needsHydration = !wasLoaded
                        applyAddedDecisionLocked(
                            todoId = cleanId,
                            created = created,
                            supersedesId = cleanSupersedes,
                            markLoaded = wasLoaded,
                        )
                    }.onFailure { failure ->
                        val unsupported = isRouteUnsupported(failure)
                        state.update { current ->
                            val prev = current.todosWorkbench.decisionsByTodoId[cleanId] ?: SpatialTodoDecisionsEntry()
                            current.copy(
                                todosWorkbench = current.todosWorkbench.copy(
                                    decisionsByTodoId = current.todosWorkbench.decisionsByTodoId + (
                                        cleanId to prev.copy(
                                            adding = false,
                                            supported = if (unsupported) false else prev.supported,
                                            error = if (unsupported) null else SpatialTodosModel.redactError(failure, current.selectedLanguageTag),
                                        )
                                        ),
                                    feedback = SpatialTodoFeedback(
                                        noticeKind = if (unsupported) SpatialTodoNoticeKind.Unsupported else null,
                                        detail = if (unsupported) null else SpatialTodosModel.redactError(failure, current.selectedLanguageTag),
                                        isError = true,
                                    ),
                                ),
                            )
                        }
                    }
                }
                if (needsHydration) {
                    loadTodoDecisions(cleanId, force = true, expectedHubGen = hubGen)
                }
            } finally {
                synchronized(hubStorageLock) {
                    if (currentGenLocked() == hubGen && activeLiveConnectionLocked() === connection && decisionWriteSeqs[cleanId] == seq) {
                        decisionWriteJobs.remove(cleanId)
                        decisionWriteSeqs.remove(cleanId)
                        clearDecisionAddingLocked(cleanId)
                    }
                }
            }
        }
        synchronized(hubStorageLock) {
            if (currentGenLocked() == hubGen && activeLiveConnectionLocked() === connection && decisionWriteSeqs[cleanId] == seq) {
                if (job.isActive) decisionWriteJobs[cleanId] = job
            } else {
                job.cancel()
            }
        }
    }

    // ---- Batch Pending Decisions Queue (`submitTodoDecisionsBatch`) ----

    fun setBatchQueueOpen(open: Boolean, expectedHubGen: Long? = null) {
        synchronized(hubStorageLock) {
            if (expectedHubGen != null && currentGenLocked() != expectedHubGen) return
            state.update { it.copy(todosWorkbench = it.todosWorkbench.copy(batchQueueOpen = open)) }
        }
    }

    fun stageBatchDecisionOption(roundKey: String, option: String?, expectedHubGen: Long? = null) {
        if (roundKey.isBlank()) return
        val cleanOpt = option?.trim()?.takeIf(String::isNotEmpty)
        synchronized(hubStorageLock) {
            if (expectedHubGen != null && currentGenLocked() != expectedHubGen) return
            if (state.value.todosWorkbench.submittingBatch) return
            state.update { current ->
                val drafts = current.todosWorkbench.batchDraftsByRoundKey
                val next = if (cleanOpt == null) {
                    drafts - roundKey
                } else {
                    drafts + (roundKey to SpatialBatchDecisionDraft(option = cleanOpt, reply = null))
                }
                current.copy(
                    todosWorkbench = current.todosWorkbench.copy(
                        batchDraftsByRoundKey = next,
                        batchResultsByRoundKey = current.todosWorkbench.batchResultsByRoundKey - roundKey,
                    ),
                )
            }
        }
    }

    fun stageBatchDecisionReply(roundKey: String, reply: String, expectedHubGen: Long? = null) {
        if (roundKey.isBlank()) return
        synchronized(hubStorageLock) {
            if (expectedHubGen != null && currentGenLocked() != expectedHubGen) return
            if (state.value.todosWorkbench.submittingBatch) return
            state.update { current ->
                val drafts = current.todosWorkbench.batchDraftsByRoundKey
                val next = if (reply.isBlank()) {
                    drafts - roundKey
                } else {
                    drafts + (roundKey to SpatialBatchDecisionDraft(option = null, reply = reply))
                }
                current.copy(
                    todosWorkbench = current.todosWorkbench.copy(
                        batchDraftsByRoundKey = next,
                        batchResultsByRoundKey = current.todosWorkbench.batchResultsByRoundKey - roundKey,
                    ),
                )
            }
        }
    }

    fun submitStagedBatchDecisions(expectedHubGen: Long? = null) {
        val hubGen: Long
        val seq: Long
        val stagedPairs: List<Pair<PendingDecisionItem, TodoDecisionBatchItem>>
        val validRoundKeys: Set<String>
        val connection: OkHttpHubConnection?
        val isDemo: Boolean
        val scope: CoroutineScope
        val api: TasksApi?
        synchronized(hubStorageLock) {
            hubGen = currentGenLocked()
            if (expectedHubGen != null && hubGen != expectedHubGen) return
            if (state.value.todosWorkbench.submittingBatch || batchJob?.isActive == true) return
            val candidates = SpatialTodosModel.batchableDecisions(state.value.hubParity.todos)
            validRoundKeys = candidates.mapTo(HashSet()) { it.roundKey }
            val drafts = state.value.todosWorkbench.batchDraftsByRoundKey
            stagedPairs = candidates.mapNotNull { item ->
                val draft = drafts[item.roundKey] ?: return@mapNotNull null
                val cleanOpt = draft.option?.trim()?.takeIf(String::isNotEmpty)
                val cleanReply = if (cleanOpt == null) draft.reply?.trim()?.takeIf(String::isNotEmpty) else null
                if (cleanOpt == null && cleanReply == null) return@mapNotNull null
                item to TodoDecisionBatchItem(
                    todoId = item.todoId,
                    option = cleanOpt,
                    reply = cleanReply,
                    expectedAskId = item.askId,
                    expectedAskedAt = item.askedAt,
                )
            }
            if (stagedPairs.isEmpty()) return
            connection = activeLiveConnectionLocked()
            isDemo = isDemoLocked()
            scope = activeScopeLocked() ?: defaultScope
            api = if (isDemo) null else activeApiLocked(hubGen)
            batchJob?.cancel()
            seq = ++batchSeq
            state.update {
                it.copy(
                    todosWorkbench = it.todosWorkbench.copy(
                        submittingBatch = true,
                        feedback = null,
                    ),
                )
            }
        }

        if (isDemo) {
            synchronized(hubStorageLock) {
                if (currentGenLocked() != hubGen || batchSeq != seq) return
                val answeredByTodoId = stagedPairs.associate { (item, wire) -> item.todoId to wire }
                val succeededKeys = stagedPairs.mapTo(HashSet()) { (item, _) -> item.roundKey }
                val results = stagedPairs.associate { (item, _) ->
                    item.roundKey to TodoDecisionBatchResult(todoId = item.todoId, ok = true, status = 200)
                }
                state.update { current ->
                    val nextTodos = current.hubParity.todos.map { todo ->
                        val ans = answeredByTodoId[todo.id]
                        if (ans != null) {
                            todo.copy(ask = null, updatedAt = nowProvider().toString())
                        } else {
                            todo
                        }
                    }
                    val remainingDrafts = current.todosWorkbench.batchDraftsByRoundKey
                        .filterKeys { it in validRoundKeys && it !in succeededKeys }
                    current.copy(
                        hubParity = current.hubParity.copy(todos = nextTodos),
                        todosWorkbench = current.todosWorkbench.copy(
                            submittingBatch = false,
                            batchDraftsByRoundKey = remainingDrafts,
                            batchResultsByRoundKey = results,
                            feedback = SpatialTodoFeedback(
                                noticeKind = SpatialTodoNoticeKind.BatchSubmitted,
                                count = stagedPairs.size,
                            ),
                        ),
                    )
                }
            }
            return
        }

        if (api == null) {
            synchronized(hubStorageLock) {
                if (currentGenLocked() == hubGen && batchSeq == seq) {
                    state.update { it.copy(todosWorkbench = it.todosWorkbench.copy(submittingBatch = false)) }
                }
            }
            return
        }

        // Group by owning manager (mirroring `TasksStore.submitDecisionBatch`) so non-default manager
        // to-dos are sent with an explicit `RequestManager` instead of falling through to the default manager.
        val groupedByManager = LinkedHashMap<String, MutableList<Pair<PendingDecisionItem, TodoDecisionBatchItem>>>()
        for (pair in stagedPairs) {
            val mgrKey = pair.first.manager?.trim().orEmpty()
            groupedByManager.getOrPut(mgrKey) { mutableListOf() }.add(pair)
        }
        val roundKeyByTodoId = stagedPairs.associate { (item, _) -> item.todoId to item.roundKey }
        val job = scope.launch(Dispatchers.IO) {
            var shouldRefresh = false
            try {
                val aggregatedResults = mutableListOf<TodoDecisionBatchResult>()
                var totalSucceeded = 0
                var totalFailed = 0
                var firstFailure: Throwable? = null
                var anyGroupSucceeded = false
                for ((mgrKey, groupPairs) in groupedByManager) {
                    val groupWireItems = groupPairs.map { it.second }
                    val res = runCatching {
                        withContext(RequestManager(mgrKey)) {
                            api.submitTodoDecisionsBatch(groupWireItems)
                        }
                    }
                    val err = res.exceptionOrNull()
                    if (err is CancellationException) throw err
                    res.onSuccess { resp ->
                        anyGroupSucceeded = true
                        aggregatedResults += resp.results
                        totalSucceeded += resp.succeeded
                        totalFailed += resp.failed
                    }.onFailure { failure ->
                        if (firstFailure == null) firstFailure = failure
                        totalFailed += groupPairs.size
                        val errMsg = SpatialTodosModel.redactError(failure, state.value.selectedLanguageTag)
                        for ((item, _) in groupPairs) {
                            aggregatedResults += TodoDecisionBatchResult(
                                todoId = item.todoId,
                                ok = false,
                                status = (failure as? HubFailure)?.status ?: 0,
                                error = errMsg,
                            )
                        }
                    }
                }
                synchronized(hubStorageLock) {
                    if (currentGenLocked() != hubGen || activeLiveConnectionLocked() !== connection || batchSeq != seq) {
                        return@launch
                    }
                    batchJob = null
                    if (!anyGroupSucceeded && firstFailure != null) {
                        val failure = firstFailure
                        val unsupported = isRouteUnsupported(failure)
                        state.update { current ->
                            current.copy(
                                todosWorkbench = current.todosWorkbench.copy(
                                    submittingBatch = false,
                                    batchResultsByRoundKey = emptyMap(),
                                    feedback = SpatialTodoFeedback(
                                        noticeKind = if (unsupported) SpatialTodoNoticeKind.Unsupported else null,
                                        detail = if (unsupported) null else SpatialTodosModel.redactError(failure, current.selectedLanguageTag),
                                        isError = true,
                                    ),
                                ),
                            )
                        }
                    } else {
                        shouldRefresh = totalSucceeded > 0 || aggregatedResults.any { it.status == 409 }
                        val sanitizedByRoundKey = buildMap<String, TodoDecisionBatchResult> {
                            for (r in aggregatedResults) {
                                val rk = roundKeyByTodoId[r.todoId] ?: continue
                                if (!r.ok) {
                                    put(rk, r.copy(error = SpatialTodosModel.redactText(r.error)))
                                }
                            }
                        }
                        val okRoundKeys = aggregatedResults
                            .filter { it.ok }
                            .mapNotNullTo(HashSet()) { roundKeyByTodoId[it.todoId] }
                        val notice = if (totalFailed > 0) {
                            SpatialTodoNoticeKind.BatchPartial
                        } else {
                            SpatialTodoNoticeKind.BatchSubmitted
                        }
                        state.update { current ->
                            val nextDrafts = current.todosWorkbench.batchDraftsByRoundKey
                                .filterKeys { it in validRoundKeys && it !in okRoundKeys }
                            current.copy(
                                todosWorkbench = current.todosWorkbench.copy(
                                    submittingBatch = false,
                                    batchDraftsByRoundKey = nextDrafts,
                                    batchResultsByRoundKey = sanitizedByRoundKey,
                                    feedback = SpatialTodoFeedback(
                                        noticeKind = notice,
                                        count = totalSucceeded,
                                        failedCount = totalFailed,
                                        isError = totalFailed > 0 && totalSucceeded == 0,
                                    ),
                                ),
                            )
                        }
                    }
                }
                if (shouldRefresh) {
                    onTodosChanged(hubGen)
                }
            } finally {
                synchronized(hubStorageLock) {
                    if (currentGenLocked() == hubGen && activeLiveConnectionLocked() === connection && batchSeq == seq) {
                        batchJob = null
                        if (state.value.todosWorkbench.submittingBatch) {
                            state.update { it.copy(todosWorkbench = it.todosWorkbench.copy(submittingBatch = false)) }
                        }
                    }
                }
            }
        }
        synchronized(hubStorageLock) {
            if (currentGenLocked() == hubGen && activeLiveConnectionLocked() === connection && batchSeq == seq) {
                if (job.isActive) batchJob = job
            } else {
                job.cancel()
            }
        }
    }

    // ---- Parked Watch Controls (`checkTaskWatch`, `stopTaskWatch`) ----

    fun checkTaskWatch(todoId: String, parkAt: String, expectedHubGen: Long? = null) {
        runWatchAction(todoId, parkAt, stop = false, expectedHubGen = expectedHubGen)
    }

    fun stopTaskWatch(todoId: String, parkAt: String, expectedHubGen: Long? = null) {
        runWatchAction(todoId, parkAt, stop = true, expectedHubGen = expectedHubGen)
    }

    private fun runWatchAction(
        todoId: String,
        parkAt: String,
        stop: Boolean,
        expectedHubGen: Long?,
    ) {
        val cleanId = todoId.trim()
        val cleanParkAt = parkAt.trim()
        if (cleanId.isEmpty() || cleanParkAt.isEmpty()) return
        val hubGen: Long
        val seq: Long
        val connection: OkHttpHubConnection?
        val isDemo: Boolean
        val scope: CoroutineScope
        val api: TasksApi?
        synchronized(hubStorageLock) {
            hubGen = currentGenLocked()
            if (expectedHubGen != null && hubGen != expectedHubGen) return
            if (isTodoBusyLocked(cleanId)) return
            val todo = findTodoLocked(cleanId) ?: return
            val watch = SpatialTodosModel.activeWatch(todo) ?: return
            if (watch.parkAt != cleanParkAt) return
            connection = activeLiveConnectionLocked()
            isDemo = isDemoLocked()
            scope = activeScopeLocked() ?: defaultScope
            api = if (isDemo) null else activeApiLocked(hubGen)
            seq = ++keyedOpSeq
            todoMutationSeqs[cleanId] = seq
            state.update { current ->
                current.copy(
                    todosWorkbench = current.todosWorkbench.copy(
                        mutatingTodoIds = current.todosWorkbench.mutatingTodoIds + cleanId,
                        feedback = null,
                    ),
                )
            }
        }

        val notice = if (stop) SpatialTodoNoticeKind.WatchStopped else SpatialTodoNoticeKind.WatchChecked

        if (isDemo) {
            synchronized(hubStorageLock) {
                if (currentGenLocked() != hubGen || todoMutationSeqs[cleanId] != seq) return
                todoMutationSeqs.remove(cleanId)
                val existing = findTodoLocked(cleanId)
                val wait = existing?.wait
                val watch = wait?.watch
                if (existing != null && wait != null && watch != null) {
                    val nextWatch = if (stop) {
                        watch.copy(stopped = true)
                    } else {
                        watch.copy(
                            observation = TodoWaitWatchObservation(
                                checkedAt = nowProvider().toString(),
                                result = TodoWaitWatchResult(exitCode = 0, summary = "Checked now · waiting for target"),
                                hit = false,
                            ),
                        )
                    }
                    applyUpdatedTodoLocked(
                        cleanId,
                        existing.copy(wait = wait.copy(watch = nextWatch), updatedAt = nowProvider().toString()),
                        notice,
                        bumpEditEpoch = false,
                    )
                } else {
                    state.update {
                        it.copy(todosWorkbench = it.todosWorkbench.copy(mutatingTodoIds = it.todosWorkbench.mutatingTodoIds - cleanId))
                    }
                }
            }
            return
        }

        if (api == null) {
            synchronized(hubStorageLock) {
                if (currentGenLocked() == hubGen && todoMutationSeqs[cleanId] == seq) {
                    todoMutationSeqs.remove(cleanId)
                    state.update {
                        it.copy(todosWorkbench = it.todosWorkbench.copy(mutatingTodoIds = it.todosWorkbench.mutatingTodoIds - cleanId))
                    }
                }
            }
            return
        }

        val job = scope.launch(Dispatchers.IO) {
            var ok = false
            try {
                val res = runCatching {
                    if (stop) api.stopTaskWatch(cleanId, cleanParkAt)
                    else api.checkTaskWatch(cleanId, cleanParkAt)
                }
                val err = res.exceptionOrNull()
                if (err is CancellationException) throw err
                synchronized(hubStorageLock) {
                    if (currentGenLocked() != hubGen || activeLiveConnectionLocked() !== connection || todoMutationSeqs[cleanId] != seq) {
                        return@launch
                    }
                    todoMutationJobs.remove(cleanId)
                    todoMutationSeqs.remove(cleanId)
                    res.onSuccess {
                        ok = true
                        state.update { current ->
                            current.copy(
                                todosWorkbench = current.todosWorkbench.copy(
                                    mutatingTodoIds = current.todosWorkbench.mutatingTodoIds - cleanId,
                                    feedback = SpatialTodoFeedback(noticeKind = notice),
                                ),
                            )
                        }
                    }.onFailure { failure ->
                        val unsupported = failure is TaskWatchUnsupportedException || isRouteUnsupported(failure)
                        state.update { current ->
                            current.copy(
                                todosWorkbench = current.todosWorkbench.copy(
                                    mutatingTodoIds = current.todosWorkbench.mutatingTodoIds - cleanId,
                                    feedback = SpatialTodoFeedback(
                                        noticeKind = if (unsupported) SpatialTodoNoticeKind.Unsupported else null,
                                        detail = if (unsupported) null else SpatialTodosModel.redactError(failure, current.selectedLanguageTag),
                                        isError = true,
                                    ),
                                ),
                            )
                        }
                    }
                }
                if (ok) {
                    onTodosChanged(hubGen)
                }
            } finally {
                synchronized(hubStorageLock) {
                    if (currentGenLocked() == hubGen && activeLiveConnectionLocked() === connection && todoMutationSeqs[cleanId] == seq) {
                        todoMutationJobs.remove(cleanId)
                        todoMutationSeqs.remove(cleanId)
                        if (cleanId in state.value.todosWorkbench.mutatingTodoIds) {
                            state.update {
                                it.copy(todosWorkbench = it.todosWorkbench.copy(mutatingTodoIds = it.todosWorkbench.mutatingTodoIds - cleanId))
                            }
                        }
                    }
                }
            }
        }
        synchronized(hubStorageLock) {
            if (currentGenLocked() == hubGen && activeLiveConnectionLocked() === connection && todoMutationSeqs[cleanId] == seq) {
                if (job.isActive) todoMutationJobs[cleanId] = job
            } else {
                job.cancel()
            }
        }
    }

    // ---- Internal Atomic State Helpers (caller MUST hold hubStorageLock) ----

    internal fun snapshotTodoMutationSeqsLocked(): Map<String, Long> =
        if (todoMutationCommitSeqs.isEmpty()) emptyMap() else HashMap(todoMutationCommitSeqs)

    internal fun currentTodoMutationSeqLocked(todoId: String): Long =
        todoMutationCommitSeqs[todoId] ?: 0L

    internal fun noteExternalTodoMutationLocked(todoId: String) {
        todoMutationCommitSeqs[todoId] = (todoMutationCommitSeqs[todoId] ?: 0L) + 1L
    }

    internal fun snapshotTodoHydrationSeqsLocked(): Map<String, Long> =
        if (todoHydrationSeqs.isEmpty()) emptyMap() else HashMap(todoHydrationSeqs)

    internal fun currentTodoHydrationSeqLocked(todoId: String): Long =
        todoHydrationSeqs[todoId] ?: 0L

    internal fun currentTodoHydratedCacheVersionLocked(todoId: String): Long =
        todoHydratedCacheVersions[todoId] ?: 0L

    internal fun currentTodoInvalidationGenLocked(todoId: String): Long =
        detailInvalidationGens[todoId] ?: 0L

    internal fun invalidateTodoDetailReadLocked(todoId: String) {
        detailInvalidationGens[todoId] = (detailInvalidationGens[todoId] ?: 0L) + 1L
    }

    internal fun cancelSupersededDetailReadLocked(todoId: String) {
        detailReadJobs.remove(todoId)?.cancel()
        detailReadSeqs.remove(todoId)
    }

    private fun applyUpdatedTodoLocked(
        todoId: String,
        updated: Todo,
        notice: SpatialTodoNoticeKind,
        bumpEditEpoch: Boolean,
        writtenNotes: String? = null,
        api: TasksApi? = null,
        startInvalidationGen: Long? = null,
        receiptAccepted: Boolean = true,
        committedCacheVersion: Long = 0L,
    ) {
        val wroteNotes = writtenNotes != null
        val currentRowBefore = findTodoLocked(todoId)
        val invalidatedUnversioned = updated.updatedAt.isNullOrBlank() &&
            startInvalidationGen != null &&
            (detailInvalidationGens[todoId] ?: 0L) != startInvalidationGen
        // If HttpTasksApi rejected a stale notes PATCH (versioned or unversioned) against a newer cached row,
        // todoNeedsDetail returns true.
        val supersededInApiCache = wroteNotes &&
            api != null &&
            api.todoNeedsDetail(updated)
        // If an unversioned write receipt was accepted at committedCacheVersion, then a newer HTTP cache update
        // advanced past it before the coordinator acquired hubStorageLock, treat the receipt as stale too.
        val supersededAfterAccept = updated.updatedAt.isNullOrBlank() &&
            committedCacheVersion > 0L &&
            api != null &&
            api.todoCacheVersion(todoId) > committedCacheVersion
        val staleMutationResponse = !receiptAccepted ||
            invalidatedUnversioned ||
            supersededInApiCache ||
            supersededAfterAccept ||
            (currentRowBefore != null && SpatialTodosModel.isOlderTodoRevision(updated.updatedAt, currentRowBefore.updatedAt))
        if (!staleMutationResponse) {
            todoMutationCommitSeqs[todoId] = (todoMutationCommitSeqs[todoId] ?: 0L) + 1L
            if (!wroteNotes && updated.updatedAt.isNullOrBlank()) {
                invalidateTodoDetailReadLocked(todoId)
            }
        }
        state.update { current ->
            val existingDetail = current.todosWorkbench.detailByTodoId[todoId]
            val hydratedAtSameRev = !staleMutationResponse &&
                !wroteNotes &&
                existingDetail?.loadedRevision != null &&
                SpatialTodosModel.nonBlankRevisionsMatch(existingDetail.loadedRevision, updated.updatedAt) &&
                todoId !in current.todosWorkbench.detailNeededTodoIds &&
                currentRowBefore != null &&
                SpatialTodosModel.nonBlankRevisionsMatch(currentRowBefore.updatedAt, updated.updatedAt)
            val effectiveUpdated = if (hydratedAtSameRev && updated.notes != currentRowBefore.notes) {
                updated.copy(notes = currentRowBefore.notes)
            } else {
                updated
            }
            val inPrimary = current.hubParity.todos.any { it.id == todoId }
            val nextPrimary = if (inPrimary && !staleMutationResponse) {
                current.hubParity.todos.map { if (it.id == todoId) effectiveUpdated else it }
            } else {
                current.hubParity.todos
            }
            val inHistory = current.todosWorkbench.historyTodos.any { it.id == todoId }
            val nextHistory = if (inHistory && !staleMutationResponse) {
                current.todosWorkbench.historyTodos.map { if (it.id == todoId) effectiveUpdated else it }
            } else {
                current.todosWorkbench.historyTodos
            }
            val nextEpochsById = if (bumpEditEpoch && !staleMutationResponse) {
                current.todosWorkbench.editSaveEpochsByTodoId + (
                    todoId to ((current.todosWorkbench.editSaveEpochsByTodoId[todoId] ?: 0L) + 1L)
                    )
            } else {
                current.todosWorkbench.editSaveEpochsByTodoId
            }
            val stillNeedsDetail = !wroteNotes && (
                todoId in current.todosWorkbench.detailNeededTodoIds ||
                    (api != null && api.todoNeedsDetail(effectiveUpdated))
                )
            val nextDetailNeeded = when {
                staleMutationResponse -> current.todosWorkbench.detailNeededTodoIds
                wroteNotes -> current.todosWorkbench.detailNeededTodoIds - todoId
                stillNeedsDetail -> current.todosWorkbench.detailNeededTodoIds + todoId
                else -> current.todosWorkbench.detailNeededTodoIds
            }
            val nextDetailById = when {
                staleMutationResponse -> current.todosWorkbench.detailByTodoId
                wroteNotes -> current.todosWorkbench.detailByTodoId + (
                    todoId to SpatialTodoDetailEntry(
                        loading = false,
                        loadedRevision = effectiveUpdated.updatedAt.orEmpty(),
                        error = null,
                    )
                    )
                stillNeedsDetail -> if (existingDetail != null) {
                    if (existingDetail.loading || existingDetail.error != null) {
                        current.todosWorkbench.detailByTodoId + (todoId to existingDetail.copy(loadedRevision = null))
                    } else {
                        current.todosWorkbench.detailByTodoId - todoId
                    }
                } else {
                    current.todosWorkbench.detailByTodoId
                }
                existingDetail?.loadedRevision != null ->
                    current.todosWorkbench.detailByTodoId + (
                        todoId to existingDetail.copy(loadedRevision = effectiveUpdated.updatedAt.orEmpty())
                        )
                else -> current.todosWorkbench.detailByTodoId
            }
            current.copy(
                hubParity = current.hubParity.copy(todos = nextPrimary),
                todosWorkbench = current.todosWorkbench.copy(
                    mutatingTodoIds = current.todosWorkbench.mutatingTodoIds - todoId,
                    historyTodos = nextHistory,
                    editSaveEpoch = if (bumpEditEpoch && !staleMutationResponse) current.todosWorkbench.editSaveEpoch + 1L else current.todosWorkbench.editSaveEpoch,
                    editSaveEpochsByTodoId = nextEpochsById,
                    detailNeededTodoIds = nextDetailNeeded,
                    detailByTodoId = nextDetailById,
                    feedback = if (staleMutationResponse) current.todosWorkbench.feedback else SpatialTodoFeedback(noticeKind = notice),
                ),
            )
        }
    }

    private fun applyDeletedTodoLocked(todoId: String) {
        detailReadJobs.remove(todoId)?.cancel()
        detailReadSeqs.remove(todoId)
        detailInvalidationGens.remove(todoId)
        todoHydrationSeqs.remove(todoId)
        todoHydratedCacheVersions.remove(todoId)
        // Advance (never remove) commit seq on delete so an older in-flight parity snapshot cannot resurrect the row.
        todoMutationCommitSeqs[todoId] = (todoMutationCommitSeqs[todoId] ?: 0L) + 1L
        onRelinquishOptimisticDoneLocked(todoId)
        val roundPrefix = "${todoId.length}:$todoId|"
        state.update { current ->
            current.copy(
                hubParity = current.hubParity.copy(
                    todos = current.hubParity.todos.filterNot { it.id == todoId },
                ),
                todosWorkbench = current.todosWorkbench.copy(
                    mutatingTodoIds = current.todosWorkbench.mutatingTodoIds - todoId,
                    editSaveEpochsByTodoId = current.todosWorkbench.editSaveEpochsByTodoId - todoId,
                    detailNeededTodoIds = current.todosWorkbench.detailNeededTodoIds - todoId,
                    detailByTodoId = current.todosWorkbench.detailByTodoId - todoId,
                    historyTodos = current.todosWorkbench.historyTodos.filterNot { it.id == todoId },
                    decisionsByTodoId = current.todosWorkbench.decisionsByTodoId - todoId,
                    batchDraftsByRoundKey = current.todosWorkbench.batchDraftsByRoundKey
                        .filterKeys { !it.startsWith(roundPrefix) },
                    batchResultsByRoundKey = current.todosWorkbench.batchResultsByRoundKey
                        .filterKeys { !it.startsWith(roundPrefix) },
                    feedback = SpatialTodoFeedback(noticeKind = SpatialTodoNoticeKind.Deleted),
                ),
            )
        }
    }

    private fun applyHistoryPageLocked(
        consumedCursor: TodoHistoryCursor,
        serverAnchorCursor: String,
        pageTodos: List<Todo>,
        nextCursor: String?,
        detailNeededIds: Set<String> = emptySet(),
        startMutSeqs: Map<String, Long> = emptyMap(),
    ) {
        state.update { current ->
            val mgrKey = consumedCursor.manager.orEmpty()
            val cleanNext = nextCursor?.trim()?.takeIf(String::isNotEmpty)
            val nextCursorObj = cleanNext?.let { consumedCursor.copy(cursor = it) }
            val nextProgress = current.todosWorkbench.historyCursorProgress + (
                mgrKey to SpatialHistoryCursorProgress(
                    serverAnchorCursor = serverAnchorCursor,
                    nextCursor = nextCursorObj,
                )
                )
            val primaryIds = current.hubParity.todos.mapTo(HashSet()) { it.id }
            val existingIds = current.todosWorkbench.historyTodos.mapTo(HashSet()) { it.id }
            val newlyAdded = pageTodos.filter { row ->
                val deletedDuringFetch = (todoMutationCommitSeqs[row.id] ?: 0L) != (startMutSeqs[row.id] ?: 0L)
                row.isDone && !deletedDuringFetch && row.id !in primaryIds && existingIds.add(row.id)
            }
            val addedDetailNeeded = newlyAdded.mapNotNull { it.id.takeIf { id -> id in detailNeededIds } }
            val merged = (current.todosWorkbench.historyTodos + newlyAdded)
                .sortedByDescending { it.done?.toEpochMilli() ?: it.updated?.toEpochMilli() ?: Long.MIN_VALUE }
            current.copy(
                todosWorkbench = current.todosWorkbench.copy(
                    historyTodos = merged,
                    detailNeededTodoIds = if (addedDetailNeeded.isNotEmpty()) {
                        current.todosWorkbench.detailNeededTodoIds + addedDetailNeeded
                    } else {
                        current.todosWorkbench.detailNeededTodoIds
                    },
                    historyCursorProgress = nextProgress,
                    historyLoading = false,
                    historyError = null,
                    feedback = if (newlyAdded.isNotEmpty()) {
                        SpatialTodoFeedback(noticeKind = SpatialTodoNoticeKind.HistoryLoaded, count = newlyAdded.size)
                    } else {
                        SpatialTodoFeedback(noticeKind = SpatialTodoNoticeKind.HistoryUpToDate)
                    },
                ),
            )
        }
    }

    private fun applyAddedDecisionLocked(
        todoId: String,
        created: TodoDecision,
        supersedesId: String,
        markLoaded: Boolean,
        overrideItems: List<TodoDecision>? = null,
    ) {
        state.update { current ->
            val prev = current.todosWorkbench.decisionsByTodoId[todoId] ?: SpatialTodoDecisionsEntry()
            val updatedItems = overrideItems ?: (
                prev.items.map { item ->
                    if (supersedesId.isNotEmpty() && item.id == supersedesId && item.supersededBy.isEmpty()) {
                        item.copy(supersededBy = created.id)
                    } else {
                        item
                    }
                } + created
                )
            current.copy(
                todosWorkbench = current.todosWorkbench.copy(
                    decisionsByTodoId = current.todosWorkbench.decisionsByTodoId + (
                        todoId to prev.copy(
                            loading = false,
                            loaded = prev.loaded || markLoaded,
                            supported = true,
                            items = updatedItems,
                            adding = false,
                            error = null,
                            saveEpoch = prev.saveEpoch + 1L,
                        )
                        ),
                    feedback = SpatialTodoFeedback(noticeKind = SpatialTodoNoticeKind.DecisionRecorded),
                ),
            )
        }
    }

    private fun clearDecisionLoadingLocked(todoId: String) {
        val prev = state.value.todosWorkbench.decisionsByTodoId[todoId] ?: return
        if (!prev.loading) return
        state.update { current ->
            val cur = current.todosWorkbench.decisionsByTodoId[todoId] ?: return@update current
            current.copy(
                todosWorkbench = current.todosWorkbench.copy(
                    decisionsByTodoId = current.todosWorkbench.decisionsByTodoId + (todoId to cur.copy(loading = false)),
                ),
            )
        }
    }

    private fun clearDecisionAddingLocked(todoId: String) {
        val prev = state.value.todosWorkbench.decisionsByTodoId[todoId] ?: return
        if (!prev.adding) return
        state.update { current ->
            val cur = current.todosWorkbench.decisionsByTodoId[todoId] ?: return@update current
            current.copy(
                todosWorkbench = current.todosWorkbench.copy(
                    decisionsByTodoId = current.todosWorkbench.decisionsByTodoId + (todoId to cur.copy(adding = false)),
                ),
            )
        }
    }

    private fun isRouteUnsupported(err: Throwable): Boolean {
        if (err is UnsupportedOperationException) return true
        val hf = err as? HubFailure ?: return false
        return hf.status == 404 || hf.status == 405 || hf.status == 501
    }
}
