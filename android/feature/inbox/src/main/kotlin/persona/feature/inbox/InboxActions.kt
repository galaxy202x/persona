package persona.feature.inbox

import android.content.res.Resources
import androidx.compose.runtime.MutableState
import persona.core.contracts.api.InboxBulkAction
import persona.core.contracts.api.InboxDoneTarget
import persona.core.designsystem.AppFeedback
import persona.core.designsystem.FeedbackAction
import persona.core.designsystem.Haptic
import persona.core.inbox.InboxMuteOption
import persona.core.inbox.InboxRecord
import persona.core.inbox.LarkContentSource
import kotlinx.coroutines.CancellationException
import kotlinx.coroutines.CoroutineScope
import kotlinx.coroutines.NonCancellable
import kotlinx.coroutines.launch
import kotlinx.coroutines.withContext

/** Refresh, optimistic row state and bulk/mute actions for the Inbox page. */
internal class InboxActions(
    private val repository: InboxRepository,
    private val scope: CoroutineScope,
    private val resources: Resources,
    private var feedback: AppFeedback?,
    private val haptics: (Haptic) -> Unit,
    val pending: MutableMap<String, Boolean>,
    val failedCompletions: MutableMap<String, Pair<InboxDoneTarget, InboxBulkAction>>,
    private val inFlight: MutableSet<String>,
    private val errorState: MutableState<String?>,
    private val refreshingState: MutableState<Boolean>,
    private val backgroundInFlightState: MutableState<Boolean>,
) {
    var error: String?
        get() = errorState.value
        set(value) { errorState.value = value }

    val refreshing: Boolean
        get() = refreshingState.value

    val backgroundInFlight: Boolean
        get() = backgroundInFlightState.value

    fun clearError() { errorState.value = null }

    fun refresh(collectNow: Boolean = true, pull: Boolean = true) {
        if (pull && refreshing) return
        if (!pull && (backgroundInFlight || refreshing)) return
        if (pull) refreshingState.value = true else backgroundInFlightState.value = true
        scope.launch {
            try {
                if (collectNow) repository.refreshNow() else repository.refresh()
                errorState.value = null
            } catch (e: CancellationException) {
                throw e
            } catch (_: Exception) {
                errorState.value = resources.getString(R.string.inbox_refresh_failed)
            } finally {
                if (pull) refreshingState.value = false else backgroundInFlightState.value = false
            }
        }
    }

    fun markAll(
        targets: List<InboxDoneTarget>,
        action: InboxBulkAction,
        contentSource: LarkContentSource?,
        undoable: Boolean = true,
        animate: Boolean = false,
        after: (() -> Unit)? = null,
        prepareRemoval: (suspend () -> Unit)? = null,
    ) {
        val done = action != InboxBulkAction.Reopen
        val asked = targets.filter { it.id !in inFlight }
        if (asked.isEmpty()) return
        asked.forEach { inFlight.add(it.id) }
        fun applyVisual() {
            asked.forEach { failedCompletions.remove(it.id) }
            haptics(doneHaptic(done))
        }
        fun dropPending() {
            asked.forEach { pending.remove(it.id); inFlight.remove(it.id) }
        }
        suspend fun send() {
            try {
                val result = repository.bulk(asked, action, contentSource)
                asked.filter { it.id in result.failed }.forEach { failedCompletions[it.id] = it to action }
                val notice = if (undoable) bulkNotice(resources, result, cleaned = action == InboxBulkAction.Dismiss) else null
                if (notice != null) {
                    val changed = result.changed.toSet()
                    val back = asked.filter { it.id in changed }.map { it.copy(version = null) }
                    val undo = if (back.isEmpty()) null else FeedbackAction(resources.getString(R.string.inbox_undo)) {
                        markAll(back, InboxBulkAction.Reopen, contentSource, undoable = false)
                    }
                    if (undo != null) feedback?.notice(notice, undo) else feedback?.notice(notice)
                }
            } catch (e: CancellationException) {
                throw e
            } catch (e: Exception) {
                asked.forEach { failedCompletions[it.id] = it to action }
            } finally {
                dropPending()
            }
        }
        val scopeJob = scope.coroutineContext[kotlinx.coroutines.Job]
        if (scopeJob != null && !scopeJob.isActive) {
            kotlinx.coroutines.CoroutineScope(NonCancellable).launch { send() }
            return
        }
        if (!animate) {
            asked.forEach { pending[it.id] = done }
            applyVisual()
            after?.invoke()
            val job = scope.launch { withContext(NonCancellable) { send() } }
            if (job.isCancelled && !job.isCompleted) {
                dropPending()
                kotlinx.coroutines.CoroutineScope(NonCancellable).launch { send() }
            }
            return
        }
        after?.invoke()
        val job = scope.launch {
            try {
                prepareRemoval?.invoke()
                asked.forEach { pending[it.id] = done }
                applyVisual()
            } finally {
                withContext(NonCancellable) { send() }
            }
        }
        if (job.isCancelled && !job.isCompleted) {
            dropPending()
            kotlinx.coroutines.CoroutineScope(NonCancellable).launch { send() }
        }
    }

    fun markDone(record: InboxRecord, done: Boolean) {
        val id = record.item.id
        if (id in pending) return
        val action = if (done) InboxBulkAction.Done else InboxBulkAction.Reopen
        pending[id] = done
        failedCompletions.remove(id)
        haptics(doneHaptic(done, single = true))
        scope.launch {
            try {
                repository.setDone(id, done)
            } catch (e: CancellationException) {
                throw e
            } catch (e: Exception) {
                failedCompletions[id] = record.doneTarget() to action
            } finally {
                pending.remove(id)
            }
        }
    }

    fun mute(record: InboxRecord, option: InboxMuteOption) {
        scope.launch {
            try {
                repository.mute(record, option)
                errorState.value = null
                feedback?.notice(resources.getString(R.string.inbox_muted_notice, option.name))
            } catch (e: CancellationException) {
                throw e
            } catch (e: Exception) {
                if (feedback?.failure(e) != true) {
                    errorState.value = resources.getString(R.string.inbox_failed_restored)
                }
            }
        }
    }
}
