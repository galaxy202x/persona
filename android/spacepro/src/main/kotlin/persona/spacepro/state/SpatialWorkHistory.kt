package persona.spacepro.state

import kotlinx.coroutines.CancellationException
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.currentCoroutineContext
import kotlinx.coroutines.ensureActive
import kotlinx.coroutines.flow.StateFlow
import kotlinx.coroutines.withContext
import persona.core.contracts.Item
import persona.core.contracts.ItemsResponse
import persona.core.contracts.SessionKey
import persona.core.contracts.api.ItemsQuery

/** A server fold and the first live step it replaces share one disclosure in the same window and history. */
internal fun workDisclosureKey(
    generation: Long,
    window: SpatialDictationOwner,
    session: SessionKey,
    history: String?,
    group: String,
): String = buildString {
    append(generation).append('/').append(window.name).append('/')
    // Session and history identifiers can themselves contain separators.
    for (part in listOf(session.machineId, session.sessionId, history.orEmpty(), group)) {
        append(part.length).append(':').append(part)
    }
}

internal fun Item.isSpatialWork(): Boolean = when (kind) {
    "tool_use", "tool_result", "thinking", "fold" -> true
    "image" -> toolUseId != null
    "text" -> role == "assistant" && (narration == true || codexHeartbeatQuiet == true)
    else -> false
}

internal fun Item.spatialWorkStep(): ToolStepSummary? {
    if (withdrawn || ((kind == "thinking" || kind == "text") && text.isNullOrBlank() && fullSize == null)) return null
    return ToolStepSummary(id, toolName.orEmpty(), text.orEmpty(), isError == true, record = this)
}

/** Reading a fold never inserts its private details into the live timeline or into another window. */
sealed interface SpatialWorkRead {
    val anchor: Item
    val history: String?

    data class Range(
        override val anchor: Item,
        override val history: String?,
        val fromSeq: Int = anchor.seq,
        val pageHistory: String? = history,
    ) : SpatialWorkRead {
        override fun toString(): String = "Range(fromSeq=$fromSeq, anchor=<redacted>)"
    }

    data class Full(
        override val anchor: Item,
        override val history: String?,
        val step: Item,
    ) : SpatialWorkRead {
        override fun toString(): String = "Full(step=<redacted>)"
    }
}

data class SpatialWorkPage(val steps: List<ToolStepSummary>, val next: SpatialWorkRead.Range? = null)

private fun String.blockPart(): Int = substringAfterLast('#', "").toIntOrNull() ?: 0

// Match the shared continuity reducer. A fold can arrive after the final reply from the same source line.
private val sourceOrder = Comparator<Item> { a, b ->
    if (a.seq == b.seq) a.id.blockPart().compareTo(b.id.blockPart()) else a.seq.compareTo(b.seq)
}

internal fun inTranscriptOrder(items: List<Item>): List<Item> {
    for (i in 1 until items.size) {
        if (sourceOrder.compare(items[i - 1], items[i]) > 0) return items.sortedWith(sourceOrder)
    }
    return items
}

/** A range read returns whole source lines. A user prompt or answer can share the first or last line. */
internal fun Item.coversWork(step: Item): Boolean {
    val range = fold ?: return false
    if (step.kind == "fold" || (!step.isSpatialWork() && !(step.kind == "text" && step.role == "assistant"))) {
        return false
    }
    return (step.seq > seq || step.seq == seq && step.id.blockPart() >= id.blockPart()) &&
        (step.seq < range.throughSeq || step.seq == range.throughSeq && step.id.blockPart() <= range.throughId.blockPart())
}

/** The socket can replay a folded tail over already visible raw steps. Count and render that work only once. */
internal fun withoutFoldedCopies(ordered: List<Item>): List<Item> {
    val folds = ordered.filter { it.kind == "fold" && it.fold != null }
    if (folds.isEmpty()) return ordered
    var start = 0
    return ordered.filterNot { item ->
        while (start < folds.size && checkNotNull(folds[start].fold).throughSeq < item.seq) start++
        var candidate = start
        while (candidate < folds.size && folds[candidate].seq <= item.seq) {
            val preceding = folds[candidate]
            if (preceding === item) break
            if (preceding.coversWork(item)) return@filterNot true
            // When a longer replay subsumes an earlier fold, its full range already contains those steps.
            val inner = item.fold
            if (inner != null) {
                val outer = checkNotNull(preceding.fold)
                if (inner.throughSeq < outer.throughSeq || inner.throughSeq == outer.throughSeq &&
                    inner.throughId.blockPart() <= outer.throughId.blockPart()
                ) return@filterNot true
            }
            candidate++
        }
        false
    }
}

internal fun SpatialWorkRead.Range.resolve(response: ItemsResponse): SpatialWorkPage? {
    val through = anchor.fold?.throughSeq ?: return null
    val remoteHistory = response.history?.takeIf(String::isNotBlank)
    if (response.fallback || (pageHistory != null && remoteHistory != null && pageHistory != remoteHistory)) return null
    if (response.items.any { it.kind == "fold" || it.seq !in fromSeq..through }) return null
    val last = response.items.lastOrNull()?.seq ?: return null
    if (response.more && (last >= through || response.items.any { it.seq > last })) return null
    val steps = inTranscriptOrder(response.items).asSequence().filter(anchor::coversWork)
        .mapNotNull { it.spatialWorkStep() }.distinctBy { it.id }.toList()
    if (steps.isEmpty() && !response.more) return null
    val next = if (response.more) copy(fromSeq = last + 1, pageHistory = pageHistory ?: remoteHistory) else null
    return SpatialWorkPage(steps, next)
}

/** The caller's composition owns cancellation. Fence both sides of the read, including same-key history resets. */
internal suspend fun readSpatialWorkPage(
    runtime: SpatialHubRuntime,
    state: StateFlow<SpatialUiState>,
    session: SessionKey,
    request: SpatialWorkRead,
    expectedHubGen: Long,
): SpatialWorkPage? = withContext(Dispatchers.IO) {
    fun stillVisible(): Boolean {
        val ui = state.value
        return runtime.lifecycleGen == expectedHubGen &&
            ui.itemsLoadBySession[session]?.historyToken == request.history &&
            request.anchor in ui.itemsBySession[session].orEmpty()
    }
    val (scope, transport) = synchronized(runtime.hubStorageLock) {
        if (!stillVisible()) return@withContext null
        (runtime.activeHubScope ?: return@withContext null) to (runtime.activeChatTransport ?: return@withContext null)
    }
    val page = try {
        when (request) {
            is SpatialWorkRead.Range -> {
                val through = request.anchor.fold?.throughSeq ?: return@withContext null
                if (request.anchor.kind != "fold" || request.anchor.seq < 0 ||
                    request.fromSeq !in request.anchor.seq..through
                ) return@withContext null
                val query = ItemsQuery(fromSeq = request.fromSeq, throughSeq = through, history = request.pageHistory)
                request.resolve(transport.items(session, query))
            }
            is SpatialWorkRead.Full -> {
                val step = request.step
                if (step.fullSize == null || step.id.isBlank() ||
                    !(request.anchor == step && step.isSpatialWork() || request.anchor.coversWork(step))
                ) return@withContext null
                val full = transport.fullItem(session, step.id)
                if (full.id != step.id || full.seq != step.seq || full.kind != step.kind ||
                    full.role != step.role || full.fullSize != null
                ) return@withContext null
                SpatialWorkPage(listOf(full.spatialWorkStep() ?: return@withContext null))
            }
        }
    } catch (cancelled: CancellationException) {
        throw cancelled
    } catch (_: Exception) {
        null // Keep transport errors and connection details out of the conversation.
    }
    currentCoroutineContext().ensureActive()
    synchronized(runtime.hubStorageLock) {
        page.takeIf { runtime.activeHubScope === scope && runtime.activeChatTransport === transport && stillVisible() }
    }
}
