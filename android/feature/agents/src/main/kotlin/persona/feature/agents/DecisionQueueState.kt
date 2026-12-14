package persona.feature.agents

import androidx.compose.runtime.Stable
import androidx.compose.runtime.getValue
import androidx.compose.runtime.mutableIntStateOf
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.setValue
import kotlinx.coroutines.CancellationException
import persona.core.contracts.TodoDecisionBatchItem
import persona.core.contracts.TodoDecisionBatchResult
import persona.core.contracts.generated.TodoDecisionGroup
import persona.core.domain.tasks.ClusteredDecisionGroup
import persona.core.domain.tasks.PendingDecisionItem
import persona.core.domain.tasks.TodoDecisionsSource
import persona.core.domain.tasks.clusterPendingDecisions
import persona.core.domain.tasks.decisionRoundKey

/** Presentation mode inside the Decision Queue sheet: mobile focused card flow or Web-aligned batch list. */
internal enum class DecisionQueueMode { Focus, Batch }

/** Per-round explicit draft selection (never pre-selected). */
internal sealed interface DecisionDraftChoice {
    data class Option(val label: String) : DecisionDraftChoice
    data class Reply(val text: String) : DecisionDraftChoice
}

internal data class DecisionBatchSummary(val succeeded: Int, val failed: Int)

/**
 * Shared state holder for the Decision Queue (`Focus` card-by-card triage + `Batch` Web-aligned multi-submit).
 * Reuses [TodoDecisionsSource], [PendingDecisionItem], and [clusterPendingDecisions] from `core/domain/tasks/TodoDecisions.kt`.
 * All drafts, two-step confirmations, and outcomes bind to each item's exact ask round (`expected_ask_id` + `expected_asked_at`).
 */
@Stable
internal class DecisionQueueState(
    private val source: TodoDecisionsSource?,
) {
    var open by mutableStateOf(false)
        private set
    var mode by mutableStateOf(DecisionQueueMode.Focus)
    var choices by mutableStateOf<Map<String, DecisionDraftChoice>>(emptyMap())
        private set
    var checkedRounds by mutableStateOf<Set<String>>(emptySet())
        private set
    var sharedReply by mutableStateOf("")
        private set
    var focusIndex by mutableIntStateOf(0)
        private set
    var skippedRounds by mutableStateOf<List<String>>(emptyList())
        private set
    var armedBatchKey by mutableStateOf<String?>(null)
        private set
    var armedFocusKey by mutableStateOf<String?>(null)
        private set
    var submitting by mutableStateOf(false)
        private set
    var refreshing by mutableStateOf(false)
        private set
    var requestError by mutableStateOf<String?>(null)
        private set
    var resultsByRound by mutableStateOf<Map<String, TodoDecisionBatchResult>>(emptyMap())
        private set
    var lastSummary by mutableStateOf<DecisionBatchSummary?>(null)
        private set
    var sessionSubmittedCount by mutableIntStateOf(0)
        private set
    var serverGroups by mutableStateOf<List<TodoDecisionGroup>?>(null)
        private set

    val enabled: Boolean get() = source != null

    val settledRounds: Set<String>
        get() = resultsByRound.filterValues { it.ok }.keys

    /** Opens the queue fresh without pre-selecting any option or carrying stale drafts. */
    fun openQueue(initialMode: DecisionQueueMode = DecisionQueueMode.Focus) {
        if (!enabled) return
        open = true
        mode = initialMode
        choices = emptyMap()
        checkedRounds = emptySet()
        sharedReply = ""
        focusIndex = 0
        skippedRounds = emptyList()
        armedBatchKey = null
        armedFocusKey = null
        requestError = null
        resultsByRound = emptyMap()
        lastSummary = null
        sessionSubmittedCount = 0
        serverGroups = null
    }

    fun closeQueue() {
        if (submitting) return
        open = false
        armedBatchKey = null
        armedFocusKey = null
    }

    /** Loads optional server same-cause clusters (`GET /api/v1/todos/decisions/groups`); falls back cleanly to flat list. */
    suspend fun loadGroups() {
        val s = source ?: return
        serverGroups = try {
            s.decisionGroups()?.groups
        } catch (cancelled: CancellationException) {
            throw cancelled
        } catch (_: Exception) {
            null
        }
    }

    fun activeItems(items: List<PendingDecisionItem>): List<PendingDecisionItem> =
        items.filter { it.roundKey !in settledRounds }

    /**
     * Ordered focus queue: unresolved, unskipped items first in original order, followed by skipped items
     * in the order they were skipped so skipped decisions remain reachable instead of being dropped.
     */
    fun focusQueue(items: List<PendingDecisionItem>): List<PendingDecisionItem> {
        val active = activeItems(items)
        if (skippedRounds.isEmpty()) return active
        val skippedSet = skippedRounds.toSet()
        val activeByKey = active.associateBy { it.roundKey }
        val unskipped = active.filter { it.roundKey !in skippedSet }
        val skipped = skippedRounds.mapNotNull { activeByKey[it] }
        return unskipped + skipped
    }

    fun currentFocusItem(items: List<PendingDecisionItem>): PendingDecisionItem? {
        val queue = focusQueue(items)
        if (queue.isEmpty()) return null
        return queue[focusIndex.coerceIn(0, queue.lastIndex)]
    }

    /** 1-based `(current, total)` position for the focused card indicator (e.g. `1 / N`), or null when empty. */
    fun focusPosition(items: List<PendingDecisionItem>): Pair<Int, Int>? {
        val queue = focusQueue(items)
        if (queue.isEmpty()) return null
        val pos = focusIndex.coerceIn(0, queue.lastIndex) + 1
        return pos to queue.size
    }

    fun focusNext(items: List<PendingDecisionItem>) {
        val queue = focusQueue(items)
        if (queue.size <= 1) return
        armedFocusKey = null
        focusIndex = (focusIndex.coerceIn(0, queue.lastIndex) + 1) % queue.size
    }

    fun focusPrevious(items: List<PendingDecisionItem>) {
        val queue = focusQueue(items)
        if (queue.size <= 1) return
        armedFocusKey = null
        focusIndex = (focusIndex.coerceIn(0, queue.lastIndex) - 1 + queue.size) % queue.size
    }

    /** Skips the current card by moving it to the back of the focus queue and advancing to the next item. */
    fun skipCurrent(items: List<PendingDecisionItem>) {
        if (submitting) return
        val queue = focusQueue(items)
        if (queue.isEmpty()) return
        val currentIdx = focusIndex.coerceIn(0, queue.lastIndex)
        val current = queue[currentIdx]
        val remainingSkipped = skippedRounds.filterNot { it == current.roundKey }
        skippedRounds = remainingSkipped + current.roundKey
        armedFocusKey = null
        requestError = null
        val nextQueue = focusQueue(items)
        if (nextQueue.isEmpty()) {
            focusIndex = 0
        } else if (currentIdx >= nextQueue.size) {
            focusIndex = 0
        } else {
            focusIndex = currentIdx
        }
    }

    fun toggleOption(roundKey: String, optionLabel: String) {
        if (submitting) return
        requestError = null
        armedBatchKey = null
        armedFocusKey = null
        val current = choices[roundKey]
        choices = if (current is DecisionDraftChoice.Option && current.label == optionLabel) {
            choices - roundKey
        } else {
            choices + (roundKey to DecisionDraftChoice.Option(optionLabel))
        }
        if (roundKey in checkedRounds) {
            checkedRounds = checkedRounds - roundKey
        }
        clearItemError(roundKey)
    }

    fun setCustomReply(roundKey: String, text: String) {
        if (submitting) return
        requestError = null
        armedBatchKey = null
        armedFocusKey = null
        choices = if (text.isEmpty()) {
            choices - roundKey
        } else {
            choices + (roundKey to DecisionDraftChoice.Reply(text))
        }
        if (text.isNotBlank() && roundKey in checkedRounds) {
            checkedRounds = checkedRounds - roundKey
        }
        clearItemError(roundKey)
    }

    fun toggleChecked(roundKey: String) {
        if (submitting) return
        requestError = null
        armedBatchKey = null
        armedFocusKey = null
        val adding = roundKey !in checkedRounds
        checkedRounds = if (adding) checkedRounds + roundKey else checkedRounds - roundKey
        if (adding && roundKey in choices) {
            choices = choices - roundKey
        }
        clearItemError(roundKey)
    }

    fun updateSharedReply(value: String) {
        if (submitting) return
        sharedReply = value
        armedBatchKey = null
    }

    fun selectAllActive(items: List<PendingDecisionItem>) {
        if (submitting) return
        armedBatchKey = null
        val activeKeys = activeItems(items).filterNot { it.isBlocked }.map { it.roundKey }.toSet()
        checkedRounds = activeKeys
        choices = choices - activeKeys
    }

    fun clearChecked() {
        if (submitting) return
        armedBatchKey = null
        checkedRounds = emptySet()
    }

    fun toggleGroupChecked(groupItems: List<PendingDecisionItem>) {
        if (submitting) return
        val activeKeys = groupItems.filterNot { it.isBlocked }.map { it.roundKey }.filter { it !in settledRounds }
        if (activeKeys.isEmpty()) return
        armedBatchKey = null
        val allSelected = activeKeys.all { it in checkedRounds }
        if (allSelected) {
            checkedRounds = checkedRounds - activeKeys.toSet()
        } else {
            checkedRounds = checkedRounds + activeKeys
            choices = choices - activeKeys.toSet()
        }
    }

    fun disarmConfirmation() {
        armedBatchKey = null
        armedFocusKey = null
    }

    fun clusteredGroups(items: List<PendingDecisionItem>, otherLabel: String): List<ClusteredDecisionGroup>? =
        clusterPendingDecisions(items, serverGroups, otherLabel)

    /** Builds the ordered batch payload from explicit per-item choices and Mode B checked items with shared reply. */
    fun buildBatchPayload(items: List<PendingDecisionItem>): List<TodoDecisionBatchItem> {
        val trimmedShared = sharedReply.trim()
        val settled = settledRounds
        val out = ArrayList<TodoDecisionBatchItem>()
        for (item in items) {
            if (item.isBlocked) continue
            val key = item.roundKey
            if (key in settled) continue
            val explicit = choices[key]
            if (explicit != null) {
                when (explicit) {
                    is DecisionDraftChoice.Option -> {
                        val label = explicit.label.trim()
                        if (label.isNotEmpty()) {
                            out += TodoDecisionBatchItem(
                                todoId = item.todoId,
                                option = label,
                                expectedAskId = item.askId,
                                expectedAskedAt = item.askedAt,
                            )
                        }
                    }
                    is DecisionDraftChoice.Reply -> {
                        val reply = explicit.text.trim()
                        if (reply.isNotEmpty()) {
                            out += TodoDecisionBatchItem(
                                todoId = item.todoId,
                                reply = reply,
                                expectedAskId = item.askId,
                                expectedAskedAt = item.askedAt,
                            )
                        }
                    }
                }
                continue
            }
            if (key in checkedRounds && trimmedShared.isNotEmpty()) {
                out += TodoDecisionBatchItem(
                    todoId = item.todoId,
                    reply = trimmedShared,
                    expectedAskId = item.askId,
                    expectedAskedAt = item.askedAt,
                )
            }
        }
        return out
    }

    fun buildFocusPayload(item: PendingDecisionItem): TodoDecisionBatchItem? {
        val explicit = choices[item.roundKey] ?: return null
        return when (explicit) {
            is DecisionDraftChoice.Option -> explicit.label.trim().takeIf(String::isNotEmpty)?.let {
                TodoDecisionBatchItem(
                    todoId = item.todoId,
                    option = it,
                    expectedAskId = item.askId,
                    expectedAskedAt = item.askedAt,
                )
            }
            is DecisionDraftChoice.Reply -> explicit.text.trim().takeIf(String::isNotEmpty)?.let {
                TodoDecisionBatchItem(
                    todoId = item.todoId,
                    reply = it,
                    expectedAskId = item.askId,
                    expectedAskedAt = item.askedAt,
                )
            }
        }
    }

    fun twoStepReadyTodoIds(items: List<PendingDecisionItem>, payload: List<TodoDecisionBatchItem>): Set<String> {
        val byId = items.associateBy { it.todoId }
        val ids = LinkedHashSet<String>()
        for (entry in payload) {
            if (byId[entry.todoId]?.requiresConfirmation == true) {
                ids += entry.todoId
            }
        }
        return ids
    }

    fun batchFingerprint(payload: List<TodoDecisionBatchItem>): String =
        payload.joinToString(";") { "${it.todoId}|${it.expectedAskId}|${it.expectedAskedAt}|${it.option.orEmpty()}|${it.reply.orEmpty()}" }

    fun isBatchConfirmArmed(items: List<PendingDecisionItem>): Boolean {
        val payload = buildBatchPayload(items)
        if (twoStepReadyTodoIds(items, payload).isEmpty()) return false
        return armedBatchKey == batchFingerprint(payload)
    }

    fun isFocusConfirmArmed(item: PendingDecisionItem): Boolean {
        if (!item.requiresConfirmation) return false
        val entry = buildFocusPayload(item) ?: return false
        return armedFocusKey == batchFingerprint(listOf(entry))
    }

    fun checkedActiveCount(items: List<PendingDecisionItem>): Int =
        activeItems(items).count { it.roundKey !in choices && it.roundKey in checkedRounds }

    fun allActiveChecked(items: List<PendingDecisionItem>): Boolean {
        val active = activeItems(items)
        return active.isNotEmpty() && active.all { it.roundKey in checkedRounds }
    }

    /**
     * Submits the current card in Focus mode.
     * Returns `true` when submitted (auto-advancing on success), or `false` if confirmation was armed or nothing ready.
     */
    suspend fun decideCurrent(items: List<PendingDecisionItem>, fallbackError: String): Boolean {
        val s = source ?: return false
        if (submitting) return false
        val item = currentFocusItem(items) ?: return false
        val entry = buildFocusPayload(item) ?: return false
        val fingerprint = batchFingerprint(listOf(entry))
        if (item.requiresConfirmation && armedFocusKey != fingerprint) {
            armedFocusKey = fingerprint
            return false
        }
        armedFocusKey = null
        submitting = true
        requestError = null
        try {
            val response = s.submitDecisionBatch(listOf(entry))
            val result = response.results.firstOrNull { it.todoId == item.todoId }
                ?: TodoDecisionBatchResult(todoId = item.todoId, ok = response.succeeded > 0)
            resultsByRound = resultsByRound + (item.roundKey to result)
            if (result.ok) {
                choices = choices - item.roundKey
                checkedRounds = checkedRounds - item.roundKey
                skippedRounds = skippedRounds.filterNot { it == item.roundKey }
                sessionSubmittedCount += 1
                val nextQueue = focusQueue(items)
                focusIndex = if (nextQueue.isEmpty()) 0 else focusIndex.coerceIn(0, nextQueue.lastIndex)
                s.refreshTodos()
            }
            return true
        } catch (cancelled: CancellationException) {
            throw cancelled
        } catch (error: Exception) {
            requestError = error.message?.takeIf(String::isNotBlank) ?: fallbackError
            return false
        } finally {
            submitting = false
        }
    }

    /**
     * Submits all ready items in Batch mode (`POST /api/v1/todos/decisions/batch`).
     * Arms two-step confirmation first when any ready item is `irreversible` or `visible_to_others`.
     */
    suspend fun submitBatch(items: List<PendingDecisionItem>, fallbackError: String): Boolean {
        val s = source ?: return false
        if (submitting) return false
        val payload = buildBatchPayload(items)
        if (payload.isEmpty()) return false
        val fingerprint = batchFingerprint(payload)
        if (twoStepReadyTodoIds(items, payload).isNotEmpty() && armedBatchKey != fingerprint) {
            armedBatchKey = fingerprint
            return false
        }
        armedBatchKey = null
        submitting = true
        requestError = null
        try {
            val response = s.submitDecisionBatch(payload)
            val submittedRounds = payload.associate { entry ->
                entry.todoId to decisionRoundKey(
                    entry.todoId,
                    entry.expectedAskedAt.orEmpty(),
                    entry.expectedAskId.orEmpty(),
                )
            }
            val nextResults = resultsByRound.toMutableMap()
            val succeededRounds = LinkedHashSet<String>()
            for (result in response.results) {
                val key = submittedRounds[result.todoId] ?: continue
                nextResults[key] = result
                if (result.ok) succeededRounds += key
            }
            resultsByRound = nextResults
            lastSummary = DecisionBatchSummary(succeeded = response.succeeded, failed = response.failed)
            if (succeededRounds.isNotEmpty()) {
                choices = choices - succeededRounds
                checkedRounds = checkedRounds - succeededRounds
                skippedRounds = skippedRounds.filterNot { it in succeededRounds }
                sessionSubmittedCount += succeededRounds.size
                if (response.failed == 0) {
                    sharedReply = ""
                }
                val nextQueue = focusQueue(items)
                focusIndex = if (nextQueue.isEmpty()) 0 else focusIndex.coerceIn(0, nextQueue.lastIndex)
                s.refreshTodos()
            }
            return true
        } catch (cancelled: CancellationException) {
            throw cancelled
        } catch (error: Exception) {
            requestError = error.message?.takeIf(String::isNotBlank) ?: fallbackError
            return false
        } finally {
            submitting = false
        }
    }

    suspend fun resendBlocked(
        item: PendingDecisionItem,
        items: List<PendingDecisionItem>,
        fallbackError: String,
    ): Boolean {
        val s = source ?: return false
        val chosen = item.effectiveBlockedChoice ?: return false
        if (submitting) return false
        submitting = true
        requestError = null
        armedBatchKey = null
        armedFocusKey = null
        try {
            s.resendBlockedDecision(item.todoId, item.askedAt, chosen, item.manager)
            resultsByRound = resultsByRound + (item.roundKey to TodoDecisionBatchResult(todoId = item.todoId, ok = true))
            skippedRounds = skippedRounds.filterNot { it == item.roundKey }
            sessionSubmittedCount += 1
            val nextQueue = focusQueue(items)
            focusIndex = if (nextQueue.isEmpty()) 0 else focusIndex.coerceIn(0, nextQueue.lastIndex)
            s.refreshTodos()
            return true
        } catch (cancelled: CancellationException) {
            throw cancelled
        } catch (error: Exception) {
            val coded = persona.core.contracts.api.hubCodedFailure(error)
            val msg = error.message?.takeIf(String::isNotBlank) ?: fallbackError
            resultsByRound = resultsByRound + (item.roundKey to TodoDecisionBatchResult(
                todoId = item.todoId,
                ok = false,
                status = if (coded?.code == persona.core.domain.tasks.CODE_ANSWER_RECORDED) null else coded?.status,
                error = msg,
            ))
            return false
        } finally {
            submitting = false
        }
    }

    suspend fun declineBlocked(
        item: PendingDecisionItem,
        items: List<PendingDecisionItem>,
        fallbackError: String,
    ): Boolean {
        val s = source ?: return false
        if (submitting) return false
        submitting = true
        requestError = null
        armedBatchKey = null
        armedFocusKey = null
        try {
            s.declineBlockedDecision(item.todoId, item.askId, item.manager)
            resultsByRound = resultsByRound + (item.roundKey to TodoDecisionBatchResult(todoId = item.todoId, ok = true))
            skippedRounds = skippedRounds.filterNot { it == item.roundKey }
            sessionSubmittedCount += 1
            val nextQueue = focusQueue(items)
            focusIndex = if (nextQueue.isEmpty()) 0 else focusIndex.coerceIn(0, nextQueue.lastIndex)
            s.refreshTodos()
            return true
        } catch (cancelled: CancellationException) {
            throw cancelled
        } catch (error: Exception) {
            val coded = persona.core.contracts.api.hubCodedFailure(error)
            val msg = error.message?.takeIf(String::isNotBlank) ?: fallbackError
            resultsByRound = resultsByRound + (item.roundKey to TodoDecisionBatchResult(
                todoId = item.todoId,
                ok = false,
                status = if (coded?.code == persona.core.domain.tasks.CODE_ANSWER_RECORDED) null else coded?.status,
                error = msg,
            ))
            return false
        } finally {
            submitting = false
        }
    }

    suspend fun refresh(fallbackError: String) {
        val s = source ?: return
        if (refreshing || submitting) return
        refreshing = true
        armedBatchKey = null
        armedFocusKey = null
        try {
            s.refreshTodos()
            loadGroups()
        } catch (cancelled: CancellationException) {
            throw cancelled
        } catch (error: Exception) {
            requestError = error.message?.takeIf(String::isNotBlank) ?: fallbackError
        } finally {
            refreshing = false
        }
    }

    private fun clearItemError(roundKey: String) {
        val existing = resultsByRound[roundKey] ?: return
        if (!existing.ok) {
            resultsByRound = resultsByRound - roundKey
        }
    }
}
