package persona.core.domain.tasks

import persona.core.contracts.Session
import persona.core.contracts.SessionKey
import persona.core.contracts.Todo
import persona.core.contracts.TodoAgent
import persona.core.contracts.generated.TodoLineKey
import persona.core.contracts.generated.TodoPhase
import persona.core.contracts.generated.TodoReason

/** A linked Agent only proves a prior round when neither its link nor its available Session was a failed start. */
internal fun TodoAgent.isPriorAgentRound(sessionLookup: ((SessionKey) -> Session?)?): Boolean {
    if (sessionId.isBlank() || dismissedAt != null || !startError.isNullOrBlank()) return false
    val session = sessionLookup?.invoke(key) ?: return true
    return session.startError.isNullOrBlank() && !session.starting
}

/** Whether a real earlier Agent round survives a later launch failure. */
fun Todo.hasPriorAgentRound(sessionLookup: ((SessionKey) -> Session?)? = null): Boolean =
    agents.any { it.isPriorAgentRound(sessionLookup) }

/** The manager's authoritative coverage marker wins even when no covering row is in the current window. */
fun Todo.isSupersededFailedStart(): Boolean =
    failedStartSuperseded == true || view?.reason == TodoReason.Superseded || view?.line?.key == TodoLineKey.Superseded.raw

/** Raw detail and legacy reads can retain this diagnostic after a later round fails to start. */
val Todo.hasStartFailureDiagnostic: Boolean get() = !startError.isNullOrBlank()

/**
 * Whether the first Agent never started, rather than a follow-up launch failing after a valid earlier round.
 * Explicit failed-start signals win; authoritative supersession and cancellation never become Retry work.
 */
fun Todo.failedToStart(sessionLookup: ((SessionKey) -> Session?)? = null): Boolean {
    if (isSupersededFailedStart() || isCancelled) return false
    if (failedStartSuperseded == false) return true
    if (hasStartFailureDiagnostic && view?.reason == TodoReason.FailedStart) return true
    val priorRound = hasPriorAgentRound(sessionLookup) || view?.phase == TodoPhase.Ready ||
        view?.reason in setOf(TodoReason.FinishedUnseen, TodoReason.FinishedRecent, TodoReason.FinishedSeen)
    return hasStartFailureDiagnostic && !priorRound
}

/** A retained diagnostic for a later launch failure, kept available without replacing the prior task state. */
fun Todo.hasFollowUpStartDiagnostic(sessionLookup: ((SessionKey) -> Session?)? = null): Boolean =
    hasStartFailureDiagnostic && !failedToStart(sessionLookup) && !isSupersededFailedStart() && !isCancelled

/** FailTodo's stored done_at is not completion while an earlier round remains open after a follow-up failure. */
fun Todo.effectiveDoneAt(sessionLookup: ((SessionKey) -> Session?)? = null): String? =
    if (hasFollowUpStartDiagnostic(sessionLookup)) null else doneAt

/** Shared closed-history boundary for triage, counts, related rows, and the history cursor. */
fun Todo.isClosedForHistory(sessionLookup: ((SessionKey) -> Session?)? = null): Boolean {
    if (isSupersededFailedStart()) return true
    if (doneAt == null) return false
    if (isCancelled || doneBy == "reported") return true
    return !hasStartFailureDiagnostic && !failedToStart(sessionLookup)
}
