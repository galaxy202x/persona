package persona.feature.assistant.health

import java.io.OutputStream
import kotlinx.coroutines.CancellationException
import kotlinx.coroutines.flow.MutableStateFlow
import kotlinx.coroutines.flow.StateFlow
import kotlinx.coroutines.flow.asStateFlow
import kotlinx.coroutines.flow.update
import persona.core.contracts.api.HubCodedFailure

/**
 * Recognizes an older Manager that does not mount the six `/api/v1/assistant/health/history` routes
 * (`docs/protocol/protocol.md`: an older Manager answers 404; a supporting Manager with no database store
 * answers 503 and an empty history answers 200).
 */
internal fun isUnsupportedHealthHistoryFailure(error: Throwable): Boolean {
    val causes = generateSequence(error) { it.cause }.take(8)
    return causes.any { cause ->
        val coded = cause as? HubCodedFailure
        coded?.status == 404 ||
            coded?.status == 501 ||
            coded?.code in setOf("not_found", "unsupported") ||
            cause is UnsupportedOperationException
    }
}

/**
 * Immutable snapshot for the permanent host-owned Health read-only history & export panel (#41744).
 *
 * State invariants:
 * - [rows] contains unique [HealthHistoryRow.stableKey] entries in server sequence order.
 * - Switching [scopeKey] (hub/manager) or [dataset] clears stale rows, errors, and export banners and advances the
 *   internal generation fence so any in-flight response from an earlier scope/dataset is discarded.
 * - Once [unsupported] is true for the current [scopeKey], errors are cleared and further loads/exports are suppressed
 *   until [bindScope] switches to a different hub or Manager.
 */
data class HealthReadOnlyHistoryState(
    val dataset: HealthHistoryDataset = HealthHistoryDataset.Intake,
    val rows: List<HealthHistoryRow> = emptyList(),
    val nextCursor: String = "0",
    val hasMore: Boolean = false,
    val highWater: String? = null,
    val loading: Boolean = false,
    val loadingMore: Boolean = false,
    val exporting: Boolean = false,
    val loaded: Boolean = false,
    val unsupported: Boolean = false,
    val error: String? = null,
    val exportError: String? = null,
    val lastExport: HealthHistoryExportResult? = null,
    val scopeKey: String = "",
)

/**
 * Bounded, generation-fenced state controller for permanent Health read-only history pagination and NDJSON export.
 */
internal class HealthReadOnlyHistoryController(
    private val api: HealthReadOnlyHistoryApi,
    private val pageLimit: Int = DEFAULT_HEALTH_HISTORY_LIMIT,
    private val unsupportedScopes: MutableSet<String> = mutableSetOf(),
    private val formatError: (Throwable) -> String = { it.message?.takeIf(String::isNotBlank) ?: it.javaClass.simpleName },
) {
    private val mutable = MutableStateFlow(HealthReadOnlyHistoryState())
    val state: StateFlow<HealthReadOnlyHistoryState> = mutable.asStateFlow()

    private var activeManager: String? = null
    private var activeDefaultManager: String? = null
    private var readGeneration: Long = 0L
    private var exportGeneration: Long = 0L

    /**
     * Rebinds the controller to a `(hubScope, manager, defaultManager)` identity.
     * Returns true when the effective scope changed and previous rows/exports were cleared.
     */
    fun bindScope(hubScope: String, manager: String? = null, defaultManager: String? = null): Boolean {
        val effectiveManager = HealthHistoryContract.effectiveManagerOverride(manager, defaultManager)
        // The 404/unsupported verdict belongs to the concrete Manager endpoint. With no explicit
        // override the request targets the current default Manager (HealthSpaceBody always passes
        // manager = null), so the key must include that default identity; otherwise switching the
        // default Manager reuses the old Manager's cached 404 (#41744).
        val targetManager = effectiveManager ?: defaultManager?.trim()?.takeIf { it.isNotEmpty() }
        val nextKey = "$hubScope|${targetManager.orEmpty()}"
        if (mutable.value.scopeKey == nextKey && activeDefaultManager == defaultManager) {
            return false
        }
        activeManager = effectiveManager
        activeDefaultManager = defaultManager
        readGeneration += 1L
        exportGeneration += 1L
        val knownUnsupported = nextKey in unsupportedScopes
        mutable.update { current ->
            HealthReadOnlyHistoryState(
                dataset = current.dataset,
                unsupported = knownUnsupported,
                scopeKey = nextKey,
            )
        }
        return true
    }

    /** Switches the active dataset (`intake`, `strength`, `samples`) and invalidates in-flight reads/exports. */
    fun selectDataset(dataset: HealthHistoryDataset): Boolean {
        val current = mutable.value
        if (current.unsupported || current.dataset == dataset) return false
        readGeneration += 1L
        exportGeneration += 1L
        mutable.update { state ->
            HealthReadOnlyHistoryState(
                dataset = dataset,
                scopeKey = state.scopeKey,
            )
        }
        return true
    }

    /** Loads the first page for the current dataset and scope, discarding stale responses if fenced out. */
    suspend fun loadInitial() {
        val snapshot = mutable.value
        if (snapshot.unsupported) return
        val dataset = snapshot.dataset
        val scopeKey = snapshot.scopeKey
        val gen = ++readGeneration
        mutable.update { current ->
            if (current.scopeKey != scopeKey || current.dataset != dataset || current.unsupported) current
            else current.copy(
                loading = true,
                loadingMore = false,
                error = null,
            )
        }
        try {
            val page = api.readPage(
                dataset = dataset,
                query = HealthHistoryQuery(
                    limit = pageLimit,
                    manager = activeManager,
                    defaultManager = activeDefaultManager,
                ),
            )
            if (gen != readGeneration) return
            mutable.update { current ->
                if (gen != readGeneration || current.scopeKey != scopeKey || current.dataset != dataset) current
                else current.copy(
                    rows = HealthHistoryContract.appendUniqueRows(emptyList(), page.changes),
                    nextCursor = page.next,
                    hasMore = page.hasMore,
                    highWater = page.highWater,
                    loading = false,
                    loadingMore = false,
                    loaded = true,
                    error = null,
                )
            }
        } catch (cancelled: CancellationException) {
            if (gen == readGeneration) {
                mutable.update { it.copy(loading = false, loadingMore = false) }
            }
            throw cancelled
        } catch (error: Exception) {
            if (gen != readGeneration) return
            if (isUnsupportedHealthHistoryFailure(error)) {
                markUnsupported(scopeKey)
                return
            }
            mutable.update { current ->
                if (gen != readGeneration || current.scopeKey != scopeKey || current.dataset != dataset) current
                else current.copy(
                    loading = false,
                    loadingMore = false,
                    error = formatError(error),
                )
            }
        }
    }

    /** Loads the next page using the current `nextCursor` and merges deduplicated rows. */
    suspend fun loadMore() {
        val snapshot = mutable.value
        if (snapshot.unsupported || snapshot.loading || snapshot.loadingMore || !snapshot.hasMore) return
        val dataset = snapshot.dataset
        val scopeKey = snapshot.scopeKey
        val cursor = snapshot.nextCursor
        val gen = ++readGeneration
        mutable.update { current ->
            if (current.scopeKey != scopeKey || current.dataset != dataset || current.unsupported) current
            else current.copy(loadingMore = true, error = null)
        }
        try {
            val page = api.readPage(
                dataset = dataset,
                query = HealthHistoryQuery(
                    after = cursor,
                    limit = pageLimit,
                    manager = activeManager,
                    defaultManager = activeDefaultManager,
                ),
            )
            if (gen != readGeneration) return
            mutable.update { current ->
                if (gen != readGeneration || current.scopeKey != scopeKey || current.dataset != dataset) current
                else current.copy(
                    rows = HealthHistoryContract.appendUniqueRows(current.rows, page.changes),
                    nextCursor = page.next,
                    hasMore = page.hasMore,
                    highWater = page.highWater ?: current.highWater,
                    loadingMore = false,
                    loaded = true,
                    error = null,
                )
            }
        } catch (cancelled: CancellationException) {
            if (gen == readGeneration) {
                mutable.update { it.copy(loadingMore = false) }
            }
            throw cancelled
        } catch (error: Exception) {
            if (gen != readGeneration) return
            if (isUnsupportedHealthHistoryFailure(error)) {
                markUnsupported(scopeKey)
                return
            }
            mutable.update { current ->
                if (gen != readGeneration || current.scopeKey != scopeKey || current.dataset != dataset) current
                else current.copy(
                    loadingMore = false,
                    error = formatError(error),
                )
            }
        }
    }

    /**
     * Streams the current dataset as NDJSON into a destination opened by [withDestination] on `Dispatchers.IO`,
     * fenced against mid-flight scope or dataset switches. Only bounded summary metadata is kept in state.
     */
    suspend fun exportCurrent(
        withDestination: suspend (writeTo: suspend (OutputStream) -> HealthHistoryExportResult) -> HealthHistoryExportResult,
    ): HealthHistoryExportResult? {
        val snapshot = mutable.value
        if (snapshot.unsupported || snapshot.exporting) return null
        val dataset = snapshot.dataset
        val scopeKey = snapshot.scopeKey
        val gen = ++exportGeneration
        mutable.update { current ->
            if (current.scopeKey != scopeKey || current.dataset != dataset || current.unsupported) current
            else current.copy(exporting = true, exportError = null)
        }
        return try {
            val result = withDestination { destination ->
                api.exportNdjson(
                    dataset = dataset,
                    query = HealthHistoryQuery(
                        manager = activeManager,
                        defaultManager = activeDefaultManager,
                    ),
                    destination = destination,
                )
            }
            if (gen != exportGeneration) return null
            mutable.update { current ->
                if (gen != exportGeneration || current.scopeKey != scopeKey || current.dataset != dataset) current
                else current.copy(
                    exporting = false,
                    exportError = null,
                    lastExport = result,
                )
            }
            result
        } catch (cancelled: CancellationException) {
            if (gen == exportGeneration) {
                mutable.update { it.copy(exporting = false) }
            }
            throw cancelled
        } catch (error: Exception) {
            if (gen != exportGeneration) return null
            if (isUnsupportedHealthHistoryFailure(error)) {
                markUnsupported(scopeKey)
                return null
            }
            mutable.update { current ->
                if (gen != exportGeneration || current.scopeKey != scopeKey || current.dataset != dataset) current
                else current.copy(
                    exporting = false,
                    exportError = formatError(error),
                )
            }
            null
        }
    }

    private fun markUnsupported(scopeKey: String) {
        unsupportedScopes += scopeKey
        readGeneration += 1L
        exportGeneration += 1L
        mutable.update { current ->
            if (current.scopeKey != scopeKey) current
            else HealthReadOnlyHistoryState(
                dataset = current.dataset,
                unsupported = true,
                scopeKey = scopeKey,
            )
        }
    }
}
