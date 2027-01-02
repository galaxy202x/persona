package persona.core.domain.lines

import persona.core.contracts.AgentState
import persona.core.contracts.Item
import persona.core.contracts.Session
import persona.core.contracts.generated.AgentPhase
import persona.core.domain.WithdrawnMessages
import persona.core.domain.sort.isBackgroundOnly

/**
 * Foreground boundary state of the newest turn in raw transcript items (aligned with Apple
 * `ChatBlock.foregroundState(in:)` #49879 and Web `turns.ts` `foregroundBoundary` / `foregroundToolPending` #40722):
 * whether the newest turn already closed via a matching `turn_duration`, interrupt, or model refusal notice, and
 * whether any foreground tool call in the newest turn is still awaiting a `tool_result` or terminal `TaskNote`.
 */
data class ForegroundTurnState(
    val lastTurnClosed: Boolean = false,
    val hasPendingForegroundTool: Boolean = false,
)

private val rawItemOrder = Comparator<Item> { a, b ->
    val bySeq = a.seq.compareTo(b.seq)
    if (bySeq != 0) bySeq else blockPart(a.id).compareTo(blockPart(b.id))
}

private fun orderedRawItems(items: List<Item>): List<Item> {
    for (i in 1 until items.size) {
        if (rawItemOrder.compare(items[i - 1], items[i]) > 0) {
            return items.sortedWith(rawItemOrder)
        }
    }
    return items
}

/** Pure single-pass extraction of [ForegroundTurnState] from raw transcript [items] (before `turn_duration` is dropped). */
fun foregroundTurnState(items: List<Item>): ForegroundTurnState {
    if (items.isEmpty()) return ForegroundTurnState()
    val hidden = WithdrawnMessages.hiddenItemIds(items)
    val ordered = orderedRawItems(items)

    var openerIds: MutableSet<String>? = null
    var previousInput: Item? = null
    var closed = false
    val openToolUses = HashSet<String>()
    val byTask = HashMap<String, String>()
    val earlierEntryPrefixes = HashSet<String>()
    val currentEntryPrefixes = HashSet<String>()

    for (item in ordered) {
        if (item.withdrawn || item.id in hidden) continue

        val isWake = item.wake == true && item.queued != true
        val isPlainInput = item.queued != true && isUserMessage(item) && item.task == null && item.toolUseId == null
        if (isWake || isPlainInput) {
            val prev = previousInput
            val continued = if (prev != null && isUserMessage(prev) && isPlainInput) {
                if (item.seq > 0 && prev.seq > 0) {
                    item.seq == prev.seq
                } else {
                    val hash = item.id.lastIndexOf('#')
                    item.seq == 0 && prev.seq == 0 &&
                        hash > 0 &&
                        prev.id.lastIndexOf('#') == hash &&
                        item.id.regionMatches(0, prev.id, 0, hash) &&
                        item.id != prev.id &&
                        openerIds?.contains(item.id) != true
                }
            } else {
                false
            }
            if (!continued) {
                if (currentEntryPrefixes.isNotEmpty()) {
                    earlierEntryPrefixes += currentEntryPrefixes
                    currentEntryPrefixes.clear()
                }
                openerIds = HashSet()
                closed = false
                openToolUses.clear()
            }
            openerIds?.let { it += item.id }
            currentEntryPrefixes += item.id.substringBeforeLast('#')
            previousInput = item
            continue
        }

        if (item.kind == "turn_duration") {
            val uid = item.turnDuration?.userItemId
            if (!uid.isNullOrEmpty() && openerIds != null && uid !in openerIds) {
                continue
            }
            val parentUuid = item.turnDuration?.parentUuid
            if (uid.isNullOrEmpty() && !parentUuid.isNullOrEmpty() && openerIds != null &&
                parentUuid in earlierEntryPrefixes && parentUuid !in currentEntryPrefixes
            ) {
                continue
            }
            previousInput = null
            closed = true
            openToolUses.clear()
            continue
        }

        if (item.kind == "notice") {
            previousInput = null
            val task = item.task
            if (task != null) {
                val tid = task.toolUseId ?: item.toolUseId ?: task.taskId?.let(byTask::get)
                val taskId = task.taskId?.takeIf(String::isNotEmpty)
                if (!tid.isNullOrEmpty() && taskId != null) byTask[taskId] = tid
                if (task.status in TERMINAL_TASK_STATUSES && !tid.isNullOrEmpty()) {
                    openToolUses -= tid
                }
                continue
            }
            if (item.compact != null) continue
            if (item.modelRefusal != null || isTurnInterrupt(item)) {
                closed = true
                openToolUses.clear()
            }
            continue
        }

        if (item.queued == true && item.role == "user") {
            openerIds?.let { it += item.id }
            currentEntryPrefixes += item.id.substringBeforeLast('#')
            previousInput = null
            closed = false
            continue
        }

        currentEntryPrefixes += item.id.substringBeforeLast('#')
        when (item.kind) {
            "tool_use" -> {
                previousInput = null
                closed = false
                val tid = item.toolUseId
                if (!tid.isNullOrEmpty()) openToolUses += tid
            }
            "tool_result" -> {
                previousInput = null
                val tid = item.toolUseId ?: item.task?.toolUseId
                if (!tid.isNullOrEmpty()) {
                    val taskId = item.task?.taskId?.takeIf(String::isNotEmpty)
                        ?: item.text?.let(TaskIndex::launchedTaskId)
                    if (taskId != null) byTask[taskId] = tid
                    openToolUses -= tid
                }
            }
            "thinking", "text", "visualization" -> {
                previousInput = null
                if (item.role == "assistant") closed = false
            }
            else -> previousInput = null
        }
    }
    return ForegroundTurnState(
        lastTurnClosed = closed,
        hasPendingForegroundTool = openToolUses.isNotEmpty(),
    )
}

/**
 * Pure foreground live-turn resolver for a chat page (aligned with Apple `ChatLiveTurnResolver` #49879 and
 * Web `ChatView.tsx` `backgroundEnded` / `compactingOnly` #40410 / #40722).
 *
 * Settles the last turn's work line when only background work remains, while compacting without streaming, or when
 * the transcript already recorded a closing foreground boundary (`turn_duration`, interrupt, or model refusal),
 * while keeping active foreground turns, pending foreground tools (#40410), streaming, awaiting, user-wait turns,
 * and subagent views live.
 */
fun isForegroundTurnLive(
    session: Session?,
    withdrawnTail: Boolean,
    awaiting: Boolean,
    streaming: Boolean = false,
    foregroundState: ForegroundTurnState = ForegroundTurnState(),
    viewingSubagent: Boolean = false,
): Boolean {
    if (withdrawnTail) return false
    if (awaiting || streaming) return true

    val sessionActive = isLiveStatus(session?.status) ||
        session?.agentState == AgentState.Working ||
        session?.view?.phase == AgentPhase.Working
    if (!sessionActive) return false
    if (viewingSubagent) return true

    val waitingOnUser = session?.status == "blocked" ||
        session?.agentState == AgentState.NeedsYou ||
        session?.view?.phase == AgentPhase.NeedsYou
    if (waitingOnUser) return true

    val backgroundOnly = session != null &&
        !foregroundState.hasPendingForegroundTool &&
        (session.isBackgroundOnly() ||
            session.backgroundWorking == true ||
            session.backgroundWaiting ||
            session.view?.reason?.kind == "background")
    if (backgroundOnly) return false

    val compactingOnly = session?.compaction?.running == true &&
        !foregroundState.hasPendingForegroundTool
    if (compactingOnly) return false

    if (foregroundState.lastTurnClosed && !foregroundState.hasPendingForegroundTool) return false

    return true
}
