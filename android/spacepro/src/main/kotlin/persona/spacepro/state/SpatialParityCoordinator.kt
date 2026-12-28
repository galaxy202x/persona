package persona.spacepro.state

import kotlinx.coroutines.CancellationException
import kotlinx.coroutines.CoroutineScope
import kotlinx.coroutines.CoroutineStart
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.Job
import kotlinx.coroutines.async
import kotlinx.coroutines.coroutineScope
import kotlinx.coroutines.flow.MutableStateFlow
import kotlinx.coroutines.flow.update
import kotlinx.coroutines.launch
import kotlinx.coroutines.withContext
import kotlin.coroutines.EmptyCoroutineContext
import kotlinx.serialization.json.JsonArray
import kotlinx.serialization.json.JsonObject
import kotlinx.serialization.json.JsonPrimitive
import kotlinx.serialization.json.booleanOrNull
import kotlinx.serialization.json.contentOrNull
import kotlinx.serialization.json.decodeFromJsonElement
import kotlinx.serialization.json.jsonObject
import okhttp3.HttpUrl.Companion.toHttpUrlOrNull
import okhttp3.Request
import okhttp3.ResponseBody.Companion.toResponseBody
import persona.core.contracts.JsonCodec
import persona.core.contracts.Session
import persona.core.contracts.SessionKey
import persona.core.contracts.Todo
import persona.core.contracts.api.ChatTransport
import persona.core.contracts.api.ConnectionState
import persona.core.contracts.api.InboxAssistantTransport
import persona.core.contracts.api.InboxFolded
import persona.core.contracts.api.MailReplyTarget
import persona.core.contracts.api.RequestManager
import persona.core.contracts.api.TasksApi
import persona.core.contracts.api.TodoHistoryCursor
import persona.core.demo.DemoHub
import persona.core.hub.HttpAssistantManagement
import persona.core.hub.HttpExtensionManagement
import persona.core.hub.HttpMachineMetricsApi
import persona.core.hub.OkHttpHubConnection
import java.time.Instant
import java.util.UUID

/**
 * Coordinates Hub parity snapshot hydration (Inbox, To-dos, Machine loads, Usage, Extensions),
 * optimistic native workbench mutations with error rollback, New Assistant chat creation,
 * and lazy chat-image fetches — strictly guarded by [hubStorageLock] and monotonic hub generations.
 */
internal class SpatialParityCoordinator(
    private val hubStorageLock: Any,
    private val state: MutableStateFlow<SpatialUiState>,
    private val defaultScope: CoroutineScope,
    private val currentGenLocked: () -> Long,
    private val activeScopeLocked: () -> CoroutineScope?,
    private val activeLiveConnectionLocked: () -> OkHttpHubConnection?,
    private val activeDemoHubLocked: () -> DemoHub?,
    private val activeChatTransportLocked: () -> ChatTransport?,
    private val activeInboxTransportLocked: () -> InboxAssistantTransport?,
    private val activeTasksApiLocked: () -> TasksApi?,
    private val activeExtensionManagementLocked: () -> HttpExtensionManagement?,
    private val activeTokenLocked: () -> String?,
    private val activeHubUrlLocked: () -> String?,
    private val isCurrentHubGen: (Long) -> Boolean,
    private val isCurrentLiveConnection: (Long, OkHttpHubConnection) -> Boolean,
    private val onSelectAssistantSession: (SessionKey, Long?, SessionKey?) -> Unit,
    private val onInvalidateMetricsHistoryLocked: () -> Unit = {},
    private val onDefaultManagerModulesLocked: (features: Set<String>) -> Unit = {},
    private val onNextTelemetryOrderSeqLocked: () -> Long = { 0L },
    private val onBeginDashboardTelemetryLocked: (dashboardOrderSeq: Long) -> Unit = {},
    private val onFinishDashboardTelemetryLocked: (dashboardOrderSeq: Long) -> Unit = {},
    private val onHasTrackedDashboardTelemetryLocked: (dashboardOrderSeq: Long) -> Boolean = { true },
    private val onIsDashboardMachineOwnerContinuousLocked: (machineId: String, dashboardOrderSeq: Long, requireTracked: Boolean) -> Boolean = { _, _, _ -> true },
    private val onRecordTelemetryOwnersLocked: (machineIds: Set<String>) -> Unit = {},
    private val onCanApplyGlobalMetricsUnsupportedLocked: (dashboardOrderSeq: Long) -> Boolean = { true },
    private val onDeferGlobalMetricsUnsupportedLocked: (dashboardOrderSeq: Long) -> Unit = {},
    private val onCanApplyDashboardHourForMachineLocked: (machineId: String, dashboardOrderSeq: Long) -> Boolean = { _, _ -> true },
    private val onCanApplyDashboardSampleForMachineLocked: (machineId: String, dashboardOrderSeq: Long) -> Boolean = { _, _ -> true },
    private val onCanApplyDashboardUsageForMachineLocked: (machineId: String, dashboardOrderSeq: Long) -> Boolean = { _, _ -> true },
    private val onCanOmitMachineInDashboardLocked: (machineId: String, dashboardOrderSeq: Long) -> Boolean = { _, _ -> true },
    private val onHasNewerInFlightHourHistoryForMachineLocked: (machineId: String, dashboardOrderSeq: Long) -> Boolean = { _, _ -> false },
    private val onDashboardMetricsAppliedLocked: (
        presentMachineIds: Set<String>,
        authoritativeHourIds: Set<String>,
        authoritativeSampleIds: Set<String>,
        authoritativeUsageIds: Set<String>,
        dashboardOrderSeq: Long,
        invalidateOmitted: Boolean,
        deferredEmptyHourClearIds: Set<String>,
        nonEmptyHourUpdatedIds: Set<String>,
        omittedKnownIds: Set<String>,
    ) -> Unit = { _, _, _, _, _, _, _, _, _ -> },
    private val onBeginExtensionsParityFetchLocked: (hubGen: Long) -> Long = { 0L },
    private val onNextLiveObservationSeqLocked: (hubGen: Long) -> Long = { 0L },
    private val onAuthoritativeExtensionsSyncedLocked: (
        hubGen: Long,
        installed: List<persona.core.contracts.api.HubExtension>,
        fetchStartSeq: Long,
        liveManagers: Set<String>?,
        liveObsSeq: Long,
        listingObsSeq: Long,
    ) -> Unit = { _, _, _, _, _, _ -> },
    private val onLegacyExtensionsSyncedLocked: (
        hubGen: Long,
        installed: List<persona.core.contracts.api.HubExtension>,
        liveObsSeq: Long,
    ) -> Unit = { _, _, _ -> },
    private val onConcreteParityObservedLocked: (hubGen: Long) -> Unit = {},
    private val onSnapshotTodoMutationSeqsLocked: () -> Map<String, Long> = { emptyMap() },
    private val onCurrentTodoMutationSeqLocked: (String) -> Long = { 0L },
    private val onSnapshotTodoHydrationSeqsLocked: () -> Map<String, Long> = { emptyMap() },
    private val onCurrentTodoHydrationSeqLocked: (String) -> Long = { 0L },
    private val onCurrentTodoHydratedCacheVersionLocked: (String) -> Long = { 0L },
    private val onNoteTodoMutatedLocked: (String) -> Unit = {},
    private val onCurrentTodoInvalidationGenLocked: (String) -> Long = { 0L },
    private val onInvalidateTodoDetailReadLocked: (String) -> Unit = {},
    private val onCancelSupersededDetailReadLocked: (String) -> Unit = {},
    private val defaultManagerDiscovery: SpatialDefaultManagerDiscovery? = null,
) {
    private var paritySyncJob: Job? = null
    /** Tracks live optimistic `setTodoDone` ownership alongside the pre-optimistic authoritative row; guarded by [hubStorageLock]. */
    private val optimisticDoneBaselines = HashMap<String, Todo>()

    internal fun relinquishOptimisticDoneLocked(todoId: String) {
        optimisticDoneBaselines.remove(todoId)
    }

    internal fun activeParitySyncJobForTest(): Job? = synchronized(hubStorageLock) { paritySyncJob }
    // R35-P2-3: Remember coalesced recovery requests arriving while a parity refresh is in flight so invalidations
    // (e.g. ManagersEvent / ExtensionOperationEvent) automatically schedule a fresh replacement listing!
    private var parityRefreshQueuedAfterInFlight: Boolean = false
    @Volatile
    internal var liveManagersProbeOverrideForTest: (suspend () -> LiveManagersProbeOutcome)? = null
    @Volatile
    internal var extensionsListingOverrideForTest: (suspend () -> persona.core.contracts.api.ExtensionListing?)? = null
    private var metricsCacheHubGen: Long = -1L
    private var metricsCache: HttpMachineMetricsApi.Cache = HttpMachineMetricsApi.Cache()
    /**
     * Bounded per-machine ring of decoded `MachineMetrics` object identities observed from [metricsCache]
     * in this hub generation. Recorded immediately when `dashboard()` returns (even if the parity coroutine
     * is later cancelled while awaiting unrelated requests) so cached 503 repeats can never look authoritative.
     */
    private val seenDashboardInstancesByMachine = HashMap<String, ArrayDeque<persona.core.contracts.MachineMetrics>>()

    private fun metricsCacheForHubLocked(hubGen: Long): HttpMachineMetricsApi.Cache {
        if (metricsCacheHubGen != hubGen) {
            metricsCacheHubGen = hubGen
            metricsCache = HttpMachineMetricsApi.Cache()
            seenDashboardInstancesByMachine.clear()
        }
        return metricsCache
    }

    /** Resets the HTTP metrics fallback cache (preserving observed-instance identity tracking across in-flight calls). Caller MUST hold [hubStorageLock]. */
    internal fun resetMetricsHttpCacheLocked() {
        metricsCache = HttpMachineMetricsApi.Cache()
    }

    /** Records decoded dashboard instances immediately under [hubStorageLock] and returns newly decoded machine IDs. */
    internal fun classifyAndRecordDashboardFetchLocked(
        hubGen: Long,
        fullMetrics: Map<String, persona.core.contracts.MachineMetrics>,
    ): Set<String> {
        metricsCacheForHubLocked(hubGen)
        val freshlyDecoded = HashSet<String>(fullMetrics.size)
        fullMetrics.forEach { (id, incoming) ->
            val ring = seenDashboardInstancesByMachine.getOrPut(id) { ArrayDeque() }
            val alreadySeen = ring.any { it === incoming }
            if (!alreadySeen) {
                freshlyDecoded.add(id)
                ring.addLast(incoming)
                while (ring.size > MAX_SEEN_CACHE_INSTANCES_PER_MACHINE) ring.removeFirst()
            }
        }
        return freshlyDecoded
    }

    internal data class DashboardFetchOutcome(
        val machines: Map<String, persona.core.contracts.MachineMetrics>,
        val freshlyDecodedIds: Set<String>,
        val partialFailure: Boolean = false,
    )

    /**
     * Validates that an HTTP 200 `/api/v1/metrics` payload has a structurally valid `machines` array where
     * every raw element survives tolerant `WireSerializer` decoding with a non-blank string `machine_id`.
     * Preserves legitimate empty arrays (`{"machines":[]}`) and tolerance for malformed optional sample
     * fields (`latest`/`points`/`usage`), while rejecting corrupted or discarded membership payloads
     * (`{}`, `{"machines":null}`, `{"machines":[{}]}`, `{"machines":"bad"}`).
     */
    internal fun isDashboardMembershipStructurallyValid(bodyText: String): Boolean {
        val root = runCatching { JsonCodec.parseToJsonElement(bodyText) }.getOrNull() as? JsonObject
            ?: return false
        val rawMachines = root["machines"] as? JsonArray ?: return false
        val decoded = runCatching {
            JsonCodec.decodeFromString<persona.core.contracts.MetricsDashboard>(bodyText)
        }.getOrNull() ?: return false
        if (decoded.machines.size != rawMachines.size) return false
        return rawMachines.indices.all { idx ->
            val rawObj = rawMachines[idx] as? JsonObject ?: return@all false
            val idEl = rawObj["machine_id"] as? JsonPrimitive
            idEl != null && idEl.isString && idEl.content.isNotBlank() && decoded.machines[idx].machineId == idEl.content
        }
    }

    /**
     * Fetches live dashboard metrics through canonical [HttpMachineMetricsApi] using a fresh per-fetch
     * cache and an HTTP observer on `/api/v1/metrics` so:
     * 1. An unavailable prior manager's cached row can never shadow a replacement manager's fresh metrics
     *    in `HttpMachineMetricsApi.dashboard()`'s `distinctBy { it.machineId }`, and
     * 2. Any per-manager non-2xx, transport/body-read error, malformed JSON, or structurally corrupted
     *    membership payload marks `partialFailure = true`, preserving omission protection for unrelated
     *    managers without coupling their fallback cache to single-machine removals.
     */
    internal suspend fun fetchDashboardWithPartialTracking(
        hubGen: Long,
        baseUrl: String,
        token: String,
        client: okhttp3.OkHttpClient,
        isCurrent: () -> Boolean,
        recordFreshlyDecoded: (Map<String, persona.core.contracts.MachineMetrics>) -> Set<String> = { byMachine ->
            classifyAndRecordDashboardFetchLocked(hubGen, byMachine)
        },
    ): DashboardFetchOutcome {
        val sawPartialFailure = java.util.concurrent.atomic.AtomicBoolean(false)
        val observingClient = client.newBuilder()
            .apply {
                interceptors().add(
                    0,
                    okhttp3.Interceptor { chain ->
                        val req = chain.request()
                        val isMetricsRoute = req.url.encodedPath.endsWith("/api/v1/metrics")
                        val response = try {
                            chain.proceed(req)
                        } catch (err: Throwable) {
                            if (isMetricsRoute) {
                                sawPartialFailure.set(true)
                            }
                            throw err
                        }
                        if (!isMetricsRoute) return@Interceptor response
                        if (!response.isSuccessful) {
                            sawPartialFailure.set(true)
                            return@Interceptor response
                        }
                        val rawBody = response.body
                        if (rawBody == null) {
                            sawPartialFailure.set(true)
                            return@Interceptor response
                        }
                        // Buffer and validate MetricsDashboard membership structure inside the observer so
                        // truncated HTTP 200 streams, malformed JSON, or structurally corrupted `machines`
                        // payloads (silently dropped by tolerant WireSerializer) mark partialFailure = true!
                        val contentType = rawBody.contentType()
                        val bodyBytes = try {
                            rawBody.use { it.bytes() }
                        } catch (err: Throwable) {
                            sawPartialFailure.set(true)
                            throw err
                        }
                        val charset = contentType?.charset(Charsets.UTF_8) ?: Charsets.UTF_8
                        val bodyText = bodyBytes.toString(charset)
                        if (!isDashboardMembershipStructurallyValid(bodyText)) {
                            sawPartialFailure.set(true)
                        }
                        response.newBuilder()
                            .body(bodyBytes.toResponseBody(contentType))
                            .build()
                    },
                )
            }
            .build()
        val dashboard = HttpMachineMetricsApi(
            baseUrl = baseUrl,
            token = token,
            client = observingClient,
            isCurrent = isCurrent,
            cache = HttpMachineMetricsApi.Cache(),
        ).dashboard()
        val byMachine = dashboard.machines.associateBy { it.machineId }
        val freshlyDecodedIds = recordFreshlyDecoded(byMachine)
        return DashboardFetchOutcome(
            machines = byMachine,
            freshlyDecodedIds = freshlyDecodedIds,
            partialFailure = sawPartialFailure.get(),
        )
    }

    internal data class LiveManagersProbeOutcome(
        val confirmed: Boolean,
        val defaultManagerOnline: Boolean,
        val defaultManagerId: String? = null,
        val liveManagerIds: Set<String>?,
        val onlineSinceById: Map<String, String> = emptyMap(),
        val segmentsByManager: Map<String, Boolean> = emptyMap(),
        val legacyUnsupported: Boolean = false,
        /** The module flags the default manager runs with; null when the roster does not say. */
        val defaultManagerModules: Set<String>? = null,
    )

    private data class ExtensionsListingOutcome(
        val startExtAuthGen: Long,
        val startExtRowMutGen: Long = 0L,
        val listing: persona.core.contracts.api.ExtensionListing?,
        val liveConfirmed: Boolean,
        val liveManagerIds: Set<String>?,
        val liveObsSeq: Long = 0L,
        val listingObsSeq: Long = 0L,
        val discoverySeq: Long = 0L,
        val confirmedDefaultManagerId: String? = null,
        val segmentsByManager: Map<String, Boolean> = emptyMap(),
        val legacyManagersUnsupported: Boolean = false,
    )

    internal fun parseLiveManagersProbe(obj: JsonObject): LiveManagersProbeOutcome {
        val unconfirmed = LiveManagersProbeOutcome(confirmed = false, defaultManagerOnline = false, liveManagerIds = null)
        // R38-P2-4: Enforce the same strict ambiguity/malformed roster rejection as Governance & Models!
        val hasTopDefault = obj.containsKey("default")
        val defaultId = if (hasTopDefault) {
            val defEl = obj["default"]
            if (defEl !is JsonPrimitive || !defEl.isString || defEl.content.isBlank()) {
                return unconfirmed
            }
            defEl.content
        } else {
            null
        }
        val managersArr = obj["managers"] as? JsonArray ?: return unconfirmed
        val onlineIds = HashSet<String>()
        val onlineSince = HashMap<String, String>()
        val seenIds = HashSet<String>()
        val segmentsByManager = LinkedHashMap<String, Boolean>()
        var defaultCount = 0
        var defaultOnline = false
        var resolvedDefaultId = defaultId
        var defaultModules: Set<String>? = null
        for (el in managersArr) {
            val mObj = el as? JsonObject ?: return unconfirmed
            val id = (mObj["id"] as? JsonPrimitive)?.takeIf { it.isString }?.content?.takeIf(String::isNotBlank)
            if (id != null && !seenIds.add(id)) return unconfirmed
            if (id != null) {
                (mObj["assistant_segments"] as? JsonPrimitive)?.takeIf { !it.isString }?.booleanOrNull?.let { segFlag ->
                    segmentsByManager[id] = segFlag
                }
            }
            // R34-P2-1: Require actual JSON booleans (never quoted "true") per server/internal/hub/managers.go:74-75!
            val onlineEl = mObj["online"]
            val online = when (onlineEl) {
                null -> false
                is JsonPrimitive -> if (onlineEl.isString || onlineEl.booleanOrNull == null) return unconfirmed else onlineEl.booleanOrNull == true
                else -> return unconfirmed
            }
            val rowDefaultEl = mObj["default"]
            val rowDefaultFlag = when (rowDefaultEl) {
                null -> false
                is JsonPrimitive -> if (rowDefaultEl.isString || rowDefaultEl.booleanOrNull == null) return unconfirmed else rowDefaultEl.booleanOrNull == true
                else -> return unconfirmed
            }
            val isDefault = if (defaultId != null) {
                id == defaultId
            } else {
                rowDefaultFlag
            }
            val since = (mObj["since"] as? JsonPrimitive)?.takeIf { it.isString }?.content?.takeIf(String::isNotBlank)
            if (id != null && online && since != null) {
                onlineIds.add(id)
                onlineSince[id] = since
            }
            if (isDefault) {
                if (id == null) return unconfirmed
                defaultCount++
                if (defaultCount > 1) return unconfirmed
                defaultOnline = online && since != null
                defaultModules = (mObj["module_features"] as? JsonArray)
                    ?.mapNotNullTo(HashSet()) { (it as? JsonPrimitive)?.takeIf(JsonPrimitive::isString)?.content }
                if (resolvedDefaultId == null) resolvedDefaultId = id
            }
        }
        val confirmed = defaultCount == 1 && defaultOnline && resolvedDefaultId != null && onlineSince[resolvedDefaultId] != null
        return LiveManagersProbeOutcome(
            confirmed = confirmed,
            defaultManagerOnline = confirmed,
            defaultManagerId = resolvedDefaultId.takeIf { confirmed },
            liveManagerIds = if (confirmed) onlineIds else null,
            onlineSinceById = if (confirmed) onlineSince else emptyMap(),
            segmentsByManager = if (confirmed) segmentsByManager else emptyMap(),
            defaultManagerModules = defaultModules.takeIf { confirmed },
        )
    }

    internal fun resolveBracketedLiveManagers(
        preProbe: LiveManagersProbeOutcome,
        postProbe: LiveManagersProbeOutcome?,
    ): Set<String>? {
        if (!preProbe.confirmed || postProbe == null || !postProbe.confirmed) return null
        val defId = preProbe.defaultManagerId ?: return null
        if (defId != postProbe.defaultManagerId) return null
        val stableOnlineIds = preProbe.onlineSinceById.entries
            .filter { (id, preSince) -> postProbe.onlineSinceById[id] == preSince }
            .mapTo(HashSet()) { it.key }
        return if (defId in stableOnlineIds) stableOnlineIds else null
    }

    /**
     * R32-P1-2 / R34-P1-1: `GET /api/v1/extensions` is a hub-retained route (`extwire/wire.go:121-125`), so a 200 OK
     * can come from cached hub state while a manager is offline. Verify live manager online status and bus connection
     * identity (`since`) via non-kept `GET /api/v1/managers` BOTH before and after fetching extensions!
     */
    private fun fetchLiveManagersProbeSync(
        connection: OkHttpHubConnection,
        baseUrl: String?,
        token: String?,
    ): LiveManagersProbeOutcome {
        val root = baseUrl?.trimEnd('/')?.toHttpUrlOrNull()
            ?: return LiveManagersProbeOutcome(confirmed = false, defaultManagerOnline = false, liveManagerIds = null)
        val bearer = token?.takeIf(String::isNotBlank)
            ?: return LiveManagersProbeOutcome(confirmed = false, defaultManagerOnline = false, liveManagerIds = null)
        val url = root.newBuilder()
            .addPathSegment("api")
            .addPathSegment("v1")
            .addPathSegment("managers")
            .build()
        val req = Request.Builder()
            .url(url)
            .header("Authorization", "Bearer $bearer")
            .header("Accept", "application/json")
            .get()
            .build()
        return try {
            connection.http.client.newCall(req).execute().use { res ->
                if (!res.isSuccessful) {
                    val legacy = res.code == 404 || res.code == 405 || res.code == 501
                    return LiveManagersProbeOutcome(
                        confirmed = false,
                        defaultManagerOnline = false,
                        liveManagerIds = null,
                        legacyUnsupported = legacy,
                    )
                }
                val text = res.body?.string().orEmpty()
                val obj = JsonCodec.parseToJsonElement(text).jsonObject
                parseLiveManagersProbe(obj)
            }
        } catch (ce: CancellationException) {
            throw ce
        } catch (_: Throwable) {
            LiveManagersProbeOutcome(confirmed = false, defaultManagerOnline = false, liveManagerIds = null)
        }
    }

    private var paritySyncSeq: Long = 0L
    /** R31-P1-1: Monotonic listing authority generation bumped on connection loss/reconnect/teardown so a pre-disconnect listing never restores extensionsAuthoritative=true! */
    private var extensionsAuthorityGen: Long = 0L
    /** R42-P2-10: Monotonic counter bumped on confirmed extension detail mutations so older Parity listings cannot clobber them! */
    private var extensionsRowMutationGen: Long = 0L
    /** Non-null from lock reservation until coroutine completion so concurrent automatic refreshes coalesce atomically. */
    private var paritySyncInFlightSeq: Long? = null
    private val inboxThreadJobs = mutableMapOf<String, Job>()
    private val inboxThreadSeq = mutableMapOf<String, Long>()

    /** Advances [extensionsAuthorityGen] and marks installed-extension authority unverified; caller MUST hold [hubStorageLock]. */
    fun invalidateExtensionsAuthorityLocked() {
        extensionsAuthorityGen += 1L
        state.update { cur ->
            if (cur.hubParity.extensionsAuthoritative) {
                cur.copy(hubParity = cur.hubParity.copy(extensionsAuthoritative = false))
            } else {
                cur
            }
        }
    }

    /** Advances [extensionsRowMutationGen] when a confirmed extension detail mutation updates Parity; caller MUST hold [hubStorageLock]. */
    fun recordExtensionRowMutationLocked() {
        extensionsRowMutationGen += 1L
    }

    /** Returns the current extensions-listing authority generation; caller MUST hold [hubStorageLock]. */
    internal fun currentExtensionsAuthorityGenLocked(): Long = extensionsAuthorityGen

    /** Returns whether a listing started at [startExtAuthGen] may still publish authoritative extension membership. */
    internal fun canPublishExtensionsListingLocked(startExtAuthGen: Long?): Boolean =
        startExtAuthGen != null && extensionsAuthorityGen == startExtAuthGen

    /** Cancels any in-flight parity refresh and inbox thread loads; caller MUST hold [hubStorageLock]. */
    fun clearLocked() {
        paritySyncSeq += 1L
        extensionsAuthorityGen += 1L
        extensionsRowMutationGen += 1L
        paritySyncInFlightSeq = null
        parityRefreshQueuedAfterInFlight = false
        paritySyncJob?.cancel()
        paritySyncJob = null
        inboxThreadJobs.values.forEach { it.cancel() }
        inboxThreadJobs.clear()
        inboxThreadSeq.clear()
        optimisticDoneBaselines.clear()
    }

    private fun isRevokedLiveLocked(connection: OkHttpHubConnection): Boolean =
        connection.state.value == ConnectionState.Revoked ||
            (state.value.workspaceMode as? WorkspaceMode.Live)?.connectionState == ConnectionState.Revoked

    /** Cancels in-flight parity work, fences pending completions, and clears busy UI state on live revocation. */
    fun invalidateOnLiveRevocationLocked() {
        paritySyncSeq += 1L
        paritySyncInFlightSeq = null
        parityRefreshQueuedAfterInFlight = false
        paritySyncJob?.cancel()
        paritySyncJob = null
        if (state.value.hubParity.loading) {
            state.update { it.copy(hubParity = it.hubParity.copy(loading = false)) }
        }
    }

    /** Refreshes Hub parity snapshot (Inbox, To-dos, Machine loads, Usage, Extensions) for native workbenches. */
    fun refreshHubParity(
        coalesceIfActive: Boolean = false,
        expectedHubGen: Long? = null,
    ) {
        val hubGen: Long
        val connection: OkHttpHubConnection?
        val demo: DemoHub?
        val childScope: CoroutineScope
        synchronized(hubStorageLock) {
            hubGen = currentGenLocked()
            if (expectedHubGen != null && hubGen != expectedHubGen) return
            connection = activeLiveConnectionLocked()
            if (connection != null && isRevokedLiveLocked(connection)) return
            demo = activeDemoHubLocked()
            childScope = activeScopeLocked() ?: defaultScope
        }
        if (connection != null) {
            refreshHubParityFor(hubGen, connection, childScope, coalesceIfActive = coalesceIfActive)
            return
        }
        if (demo != null) {
            childScope.launch(Dispatchers.IO) {
                val refreshed = runCatching { SpatialParityCodecs.parseInboxItems(demo.inbox()) }.getOrNull() ?: return@launch
                synchronized(hubStorageLock) {
                    if (currentGenLocked() != hubGen || activeDemoHubLocked() !== demo) return@launch
                    state.update { current ->
                        // Keep local stateful demo mutations & Wave 36 enrichments across demo parity refreshes.
                        val prevById = current.hubParity.inboxItems.associateBy { it.id }
                        val merged = refreshed.map { item ->
                            val prev = prevById[item.id] ?: return@map item
                            item.copy(
                                done = prev.done,
                                doneBy = prev.doneBy,
                                unread = prev.unread,
                                version = prev.version ?: item.version,
                                folder = prev.folder,
                                folderBy = prev.folderBy,
                                suggestion = prev.suggestion,
                                muteOptions = prev.muteOptions.ifEmpty { item.muteOptions },
                                linkedStatusLine = prev.linkedStatusLine ?: item.linkedStatusLine,
                            )
                        }
                        current.copy(hubParity = current.hubParity.copy(inboxItems = merged, loading = false))
                    }
                }
            }
        }
    }

    fun refreshHubParityFor(
        hubGen: Long,
        connection: OkHttpHubConnection,
        childScope: CoroutineScope,
        coalesceIfActive: Boolean = false,
    ) {
        val seq: Long
        val inbox: InboxAssistantTransport?
        val tasks: TasksApi?
        val extMgmt: HttpExtensionManagement?
        val token: String?
        val baseUrl: String?
        val dashboardOrderSeq: Long
        val extensionsFetchSeq: Long
        synchronized(hubStorageLock) {
            if (currentGenLocked() != hubGen ||
                activeLiveConnectionLocked() !== connection ||
                isRevokedLiveLocked(connection)
            ) return
            if (coalesceIfActive && (paritySyncInFlightSeq != null || paritySyncJob?.isActive == true)) {
                parityRefreshQueuedAfterInFlight = true
                return
            }
            parityRefreshQueuedAfterInFlight = false
            paritySyncSeq += 1L
            seq = paritySyncSeq
            paritySyncInFlightSeq = seq
            paritySyncJob?.cancel()
            paritySyncJob = null
            extensionsFetchSeq = onBeginExtensionsParityFetchLocked(hubGen)
            inbox = activeInboxTransportLocked()
            tasks = activeTasksApiLocked()
            extMgmt = activeExtensionManagementLocked()
            token = activeTokenLocked()
            baseUrl = connection.route.value?.endpoint?.url ?: activeHubUrlLocked()
            metricsCacheForHubLocked(hubGen)
            dashboardOrderSeq = onNextTelemetryOrderSeqLocked()
            onBeginDashboardTelemetryLocked(dashboardOrderSeq)
            state.update { it.copy(hubParity = it.hubParity.copy(loading = true)) }
        }

        val job = childScope.launch(Dispatchers.IO, start = CoroutineStart.LAZY) {
            try {
                var startTodoMutationSeqs: Map<String, Long> = emptyMap()
                var startTodoHydrationSeqs: Map<String, Long> = emptyMap()
                val stillAuthorized = synchronized(hubStorageLock) {
                    val ok = currentGenLocked() == hubGen &&
                        activeLiveConnectionLocked() === connection &&
                        paritySyncSeq == seq &&
                        !isRevokedLiveLocked(connection)
                    if (ok) {
                        startTodoMutationSeqs = onSnapshotTodoMutationSeqsLocked()
                        startTodoHydrationSeqs = onSnapshotTodoHydrationSeqsLocked()
                    }
                    ok
                }
                if (!stillAuthorized) return@launch
                coroutineScope {
                val inboxDeferred = async {
                    if (inbox == null) null
                    else runCatching { SpatialParityCodecs.parseInboxItems(inbox.inbox("0", InboxFolded.Include)) }.getOrNull()
                }
                val todoListDeferred = async {
                    if (tasks == null) null
                    else runCatching {
                        val snap = tasks.todoList()
                        val needed = snap.todos.filter { tasks.todoNeedsDetail(it) }.mapTo(HashSet()) { it.id }
                        snap to needed
                    }.getOrNull()
                }
                val usageDeferred = async {
                    if (token == null || baseUrl == null) null
                    else runCatching {
                        val assistantMgmt = HttpAssistantManagement(
                            baseUrl = baseUrl,
                            token = token,
                            client = connection.http.client,
                            isCurrent = { isCurrentLiveConnection(hubGen, connection) },
                        )
                        coroutineScope {
                            val daysReq = async { runCatching { assistantMgmt.usageDays(30).days }.getOrNull() }
                            val hoursReq = async { runCatching { assistantMgmt.usageHours(7) }.getOrNull() }
                            val projectsReq = async { runCatching { assistantMgmt.usageProjects() }.getOrNull() }
                            val days = daysReq.await() ?: return@coroutineScope null
                            SpatialParityCodecs.summarizeTokenUsage(
                                days = days,
                                activeWindowsCount = 0,
                                hourlyUsage = hoursReq.await(),
                                projectUsage = projectsReq.await(),
                            )
                        }
                    }.getOrNull()
                }
                val extensionsListingDeferred = async {
                    val listingOverride = extensionsListingOverrideForTest
                    if (extMgmt == null && listingOverride == null) {
                        null
                    } else {
                        // R31-P1-1 / R42-P2-10: Capture listing authority & row-mutation generations right before dispatch
                        // so a disconnect/reconnect OR a confirmed extension detail mutation fences older listings!
                        var startExtRowMutGen = 0L
                        val (startExtAuthGen, liveObsSeq, parityDiscoverySeq) = synchronized(hubStorageLock) {
                            if (currentGenLocked() != hubGen ||
                                activeLiveConnectionLocked() !== connection ||
                                isRevokedLiveLocked(connection)
                            ) {
                                Triple(-1L, 0L, 0L)
                            } else {
                                startExtRowMutGen = extensionsRowMutationGen
                                Triple(
                                    extensionsAuthorityGen,
                                    onNextLiveObservationSeqLocked(hubGen),
                                    defaultManagerDiscovery?.nextSeqLocked() ?: 0L,
                                )
                            }
                        }
                        if (startExtAuthGen < 0L) return@async null
                        // R32-P1-2 / R34-P1-1: Bracket kept GET /api/v1/extensions with pre AND post GET /api/v1/managers
                        // probes and require the exact same live connection `since` identity across the entire fetch!
                        val probeOverride = liveManagersProbeOverrideForTest
                        if (!isCurrentLiveConnection(hubGen, connection)) return@async null
                        val probeSocketGen = connection.currentHello.value?.generation
                        val preProbe = probeOverride?.invoke() ?: fetchLiveManagersProbeSync(connection, baseUrl, token)
                        // R53-P2-3: Allocate `listingObsSeq` immediately BEFORE `extMgmt.listing()` (AFTER `/managers`
                        // pre-probe completes!) so a listing started after a delayed pack-probe 404 + reinstall carries
                        // a strictly newer observation sequence than that 404 probe, while preserving pre-probe
                        // `liveObsSeq` ordering for Governance's negative-probe fencing!
                        val listingObsSeq = synchronized(hubStorageLock) {
                            if (currentGenLocked() != hubGen ||
                                activeLiveConnectionLocked() !== connection ||
                                isRevokedLiveLocked(connection)
                            ) {
                                -1L
                            } else {
                                // A hello that came while the roster was read is newer than the roster.
                                if (connection.currentHello.value?.generation == probeSocketGen) {
                                    preProbe.defaultManagerModules?.let(onDefaultManagerModulesLocked)
                                }
                                onNextLiveObservationSeqLocked(hubGen)
                            }
                        }
                        if (listingObsSeq < 0L) return@async null
                        val listing = runCatching {
                            if (listingOverride != null) listingOverride.invoke() else extMgmt?.listing()
                        }
                            .onFailure { if (it is CancellationException) throw it }
                            .getOrNull()
                        val postProbeAuthorized = synchronized(hubStorageLock) {
                            currentGenLocked() == hubGen &&
                                activeLiveConnectionLocked() === connection &&
                                !isRevokedLiveLocked(connection)
                        }
                        val postProbe = if (listing != null && preProbe.confirmed && postProbeAuthorized && isCurrentLiveConnection(hubGen, connection)) {
                            probeOverride?.invoke() ?: fetchLiveManagersProbeSync(connection, baseUrl, token)
                        } else {
                            null
                        }
                        val stableOnlineIds = if (listing != null) {
                            resolveBracketedLiveManagers(preProbe, postProbe)
                        } else {
                            null
                        }
                        val liveConfirmed = listing != null && stableOnlineIds != null
                        if (!liveConfirmed) {
                            // R30-P1-1 / R32-P1-2: Immediately publish loss of installed-extension authority under the
                            // current parity sequence without waiting for unrelated parity requests to finish!
                            synchronized(hubStorageLock) {
                                if (currentGenLocked() == hubGen &&
                                    activeLiveConnectionLocked() === connection &&
                                    paritySyncSeq == seq &&
                                    extensionsAuthorityGen == startExtAuthGen
                                ) {
                                    state.update { cur ->
                                        if (cur.hubParity.extensionsAuthoritative) {
                                            cur.copy(hubParity = cur.hubParity.copy(extensionsAuthoritative = false))
                                        } else {
                                            cur
                                        }
                                    }
                                }
                            }
                        }
                        ExtensionsListingOutcome(
                            startExtAuthGen = startExtAuthGen,
                            startExtRowMutGen = startExtRowMutGen,
                            listing = listing,
                            liveConfirmed = liveConfirmed,
                            liveManagerIds = stableOnlineIds,
                            liveObsSeq = liveObsSeq,
                            listingObsSeq = listingObsSeq,
                            discoverySeq = parityDiscoverySeq,
                            confirmedDefaultManagerId = if (liveConfirmed) preProbe.defaultManagerId else null,
                            segmentsByManager = if (liveConfirmed) {
                                postProbe?.segmentsByManager?.ifEmpty { preProbe.segmentsByManager } ?: preProbe.segmentsByManager
                            } else {
                                emptyMap()
                            },
                            legacyManagersUnsupported = preProbe.legacyUnsupported,
                        )
                    }
                }
                val subscriptionsDeferred = async {
                    if (extMgmt == null) {
                        null
                    } else {
                        runCatching { extMgmt.subscriptionSummary() }.getOrNull()
                    }
                }
                val metricsDeferred = async {
                    if (token == null || baseUrl == null) null
                    else try {
                        val outcome = fetchDashboardWithPartialTracking(
                            hubGen = hubGen,
                            baseUrl = baseUrl,
                            token = token,
                            client = connection.http.client,
                            isCurrent = { isCurrentLiveConnection(hubGen, connection) },
                            recordFreshlyDecoded = { byMachine ->
                                synchronized(hubStorageLock) {
                                    if (currentGenLocked() != hubGen || activeLiveConnectionLocked() !== connection) {
                                        emptySet()
                                    } else {
                                        classifyAndRecordDashboardFetchLocked(hubGen, byMachine)
                                    }
                                }
                            },
                        )
                        Result.success(outcome)
                    } catch (cancelled: CancellationException) {
                        throw cancelled
                    } catch (err: Exception) {
                        Result.failure<DashboardFetchOutcome>(err)
                    }
                }

                val inboxItems = inboxDeferred.await()
                val todoListOutcome = todoListDeferred.await()
                val todoSnapshot = todoListOutcome?.first
                val todoDetailNeededIds = todoListOutcome?.second
                val todoSnapshotCacheVersions = todoSnapshot?.cacheVersionsByTodoId?.takeIf { it.isNotEmpty() }
                val usage = usageDeferred.await()
                val extensionsOutcome = extensionsListingDeferred.await()
                val extensionsAuthorityStartGen = extensionsOutcome?.startExtAuthGen
                val extensionsListing = extensionsOutcome?.listing
                val extensionsLiveConfirmed = extensionsOutcome?.liveConfirmed == true
                val extensionsLiveManagers = extensionsOutcome?.liveManagerIds
                val extensionsLiveObsSeq = extensionsOutcome?.liveObsSeq ?: 0L
                val extensionsListingObsSeq = extensionsOutcome?.listingObsSeq ?: extensionsLiveObsSeq
                val subscriptions = subscriptionsDeferred.await()
                // R40-P2-3: Fetch manager-pinned subscription summaries when multiple managers own extensions so
                // same-ID installations on manager B never display manager A's default-manager subscription counts!
                val subscriptionsOwner = extensionsOutcome?.confirmedDefaultManagerId
                val subscriptionsByManager: Map<String, List<persona.core.contracts.api.SubscriptionSummaryLine>>? = if (extMgmt != null) {
                    val managerIds = linkedSetOf<String>()
                    extensionsListing?.extensions?.forEach { ext ->
                        ext.manager?.trim()?.takeIf(String::isNotEmpty)?.let { managerIds += it }
                    }
                    extensionsOutcome?.liveManagerIds?.forEach { id ->
                        id.trim().takeIf(String::isNotEmpty)?.let { managerIds += it }
                    }
                    subscriptionsOwner?.trim()?.takeIf(String::isNotEmpty)?.let { managerIds += it }
                    if (managerIds.isEmpty()) {
                        null
                    } else {
                        coroutineScope {
                            managerIds.map { mgr ->
                                async {
                                    mgr to runCatching {
                                        kotlinx.coroutines.withContext(persona.core.contracts.api.RequestManager(mgr)) {
                                            extMgmt.subscriptionSummary()
                                        }
                                    }.onFailure { if (it is CancellationException) throw it }.getOrNull()
                                }
                            }.mapNotNull { def ->
                                val (mgr, list) = def.await()
                                list?.let { mgr to it }
                            }.toMap()
                        }
                    }
                } else {
                    null
                }
                // R41-P2-4 / R42-P2-9: Prefer the manager-pinned summary for the confirmed default manager; restrict
                // unpinned fallback strictly to established legacy single-manager hubs (never transient /managers errors)!
                val resolvedDefaultSubscriptions = when {
                    subscriptionsOwner != null -> subscriptionsByManager?.get(subscriptionsOwner)
                    extensionsOutcome?.legacyManagersUnsupported == true && subscriptionsByManager == null -> subscriptions
                    else -> null
                }
                val metricsResult = metricsDeferred.await()
                val metricsOutcome = metricsResult?.getOrNull()
                val fullMetrics = metricsOutcome?.machines
                val freshlyDecodedIds = metricsOutcome?.freshlyDecodedIds
                val partialDashboardFailure = metricsOutcome?.partialFailure == true
                val metricsUnsupported = metricsResult?.exceptionOrNull() is persona.core.contracts.api.MetricsUnavailable

                synchronized(hubStorageLock) {
                    if (currentGenLocked() != hubGen ||
                        activeLiveConnectionLocked() !== connection ||
                        paritySyncSeq != seq ||
                        isRevokedLiveLocked(connection)
                    ) return@coroutineScope
                    val extGenMatches = canPublishExtensionsListingLocked(extensionsAuthorityStartGen)
                    val extRowsUnmutated = extensionsOutcome != null &&
                        extensionsOutcome.startExtRowMutGen == extensionsRowMutationGen
                    val canPublishExtensionsRows = extGenMatches && extRowsUnmutated
                    // R39-P2-1 / R48-P1-1: Publish confirmed default manager & live assistant_segments from bracketed
                    // parity probes, OR record a confirmed legacy-null observation when `/managers` returns 404/405/501
                    // on a single-manager legacy hub so initial `onReady` ownership invalidation clears cleanly!
                    var legacyConfirmedNoConcrete = false
                    if (extGenMatches && extensionsLiveConfirmed) {
                        val confirmedDef = extensionsOutcome.confirmedDefaultManagerId
                        val discoverySeq = extensionsOutcome.discoverySeq
                        if (confirmedDef != null && discoverySeq > 0L) {
                            defaultManagerDiscovery?.recordLocked(hubGen, discoverySeq, confirmedDef)
                        }
                        val segs = extensionsOutcome.segmentsByManager
                        if (segs.isNotEmpty() && discoverySeq > 0L) {
                            defaultManagerDiscovery?.recordManagerSegmentsLocked(
                                currentHubGen = hubGen,
                                discoverySeq = discoverySeq,
                                segmentsByManager = segs,
                            )
                        }
                    } else if (extGenMatches &&
                        extensionsOutcome?.legacyManagersUnsupported == true &&
                        extensionsOutcome.discoverySeq > 0L
                    ) {
                        val curState = state.value
                        val hasConcreteSignal = curState.hubParity.extensions.any { !it.manager.isNullOrBlank() } ||
                            extensionsOutcome.listing?.extensions?.any { !it.manager.isNullOrBlank() } == true ||
                            curState.sessions.any { !it.manager.isNullOrBlank() } ||
                            curState.machines.any { !it.manager.isNullOrBlank() } ||
                            defaultManagerDiscovery?.hasObservedConcreteManagerLocked(hubGen) == true
                        if (!hasConcreteSignal) {
                            legacyConfirmedNoConcrete = true
                            defaultManagerDiscovery?.recordLocked(hubGen, extensionsOutcome.discoverySeq, null)
                        }
                    }
                    // R37-P2-9 / R42-P2-10: Queue one follow-up parity refresh when an older listing was discarded due
                    // to authority invalidation OR an intervening confirmed extension mutation!
                    if (extensionsOutcome != null && ((!extGenMatches && !state.value.hubParity.extensionsAuthoritative) || (extGenMatches && !extRowsUnmutated))) {
                        parityRefreshQueuedAfterInFlight = true
                    }
                    applyParityResultLocked(
                        hubGen = hubGen,
                        dashboardOrderSeq = dashboardOrderSeq,
                        inboxItems = inboxItems,
                        todos = todoSnapshot?.todos,
                        todoDetailNeededIds = todoDetailNeededIds,
                        todoMutationStartSeqs = startTodoMutationSeqs,
                        todoHydrationStartSeqs = startTodoHydrationSeqs,
                        todoSnapshotCacheVersions = todoSnapshotCacheVersions,
                        todoClosedCursors = todoSnapshot?.closedCursors,
                        usage = usage,
                        extensions = if (canPublishExtensionsRows) extensionsListing?.extensions else null,
                        extensionsFetchSeq = extensionsFetchSeq,
                        extensionsAttempted = (extMgmt != null || extensionsListingOverrideForTest != null) && canPublishExtensionsRows,
                        extensionsLiveConfirmed = canPublishExtensionsRows && extensionsLiveConfirmed,
                        extensionsLiveManagers = if (canPublishExtensionsRows) extensionsLiveManagers else null,
                        extensionsLiveObsSeq = if (canPublishExtensionsRows) extensionsLiveObsSeq else 0L,
                        extensionsListingObsSeq = if (canPublishExtensionsRows) extensionsListingObsSeq else 0L,
                        extensionsCanInstall = if (extGenMatches) extensionsListing?.canInstall else null,
                        extensionsMarketsEnabled = if (extGenMatches) extensionsListing?.markets else null,
                        subscriptions = if (extGenMatches) resolvedDefaultSubscriptions else null,
                        subscriptionsOwner = if (extGenMatches) subscriptionsOwner else null,
                        subscriptionsByManager = if (extGenMatches) subscriptionsByManager else null,
                        fullMetrics = fullMetrics,
                        freshlyDecodedIds = freshlyDecodedIds,
                        metricsUnsupported = metricsUnsupported,
                        partialDashboardFailure = partialDashboardFailure,
                        requireTrackedOwners = true,
                    )
                    if (canPublishExtensionsRows && legacyConfirmedNoConcrete && extensionsListing != null) {
                        onLegacyExtensionsSyncedLocked(hubGen, extensionsListing.extensions, extensionsListingObsSeq)
                    }
                }
                }
            } finally {
                var runQueuedFollowUp = false
                synchronized(hubStorageLock) {
                    onFinishDashboardTelemetryLocked(dashboardOrderSeq)
                    if (paritySyncInFlightSeq == seq) {
                        paritySyncInFlightSeq = null
                    }
                    if (paritySyncSeq == seq) {
                        paritySyncJob = null
                        val liveAllowed = currentGenLocked() == hubGen &&
                            activeLiveConnectionLocked() === connection &&
                            !isRevokedLiveLocked(connection)
                        if (parityRefreshQueuedAfterInFlight && liveAllowed) {
                            parityRefreshQueuedAfterInFlight = false
                            runQueuedFollowUp = true
                        } else {
                            parityRefreshQueuedAfterInFlight = false
                            if (state.value.hubParity.loading) {
                                state.update { it.copy(hubParity = it.hubParity.copy(loading = false)) }
                            }
                        }
                    }
                }
                if (runQueuedFollowUp) {
                    refreshHubParityFor(hubGen, connection, childScope, coalesceIfActive = false)
                }
            }
        }
        job.invokeOnCompletion {
            synchronized(hubStorageLock) {
                onFinishDashboardTelemetryLocked(dashboardOrderSeq)
            }
        }
        val shouldStart = synchronized(hubStorageLock) {
            if (currentGenLocked() == hubGen &&
                activeLiveConnectionLocked() === connection &&
                paritySyncSeq == seq
            ) {
                paritySyncJob = job
                true
            } else {
                if (paritySyncInFlightSeq == seq) {
                    paritySyncInFlightSeq = null
                }
                onFinishDashboardTelemetryLocked(dashboardOrderSeq)
                job.cancel()
                false
            }
        }
        if (shouldStart) {
            job.start()
        }
    }

    /** Applies a parity/dashboard result under [hubStorageLock] with cache-repeat and cross-request order fencing. */
    internal fun applyParityResultLocked(
        hubGen: Long,
        dashboardOrderSeq: Long,
        inboxItems: List<InboxItemSummary>? = null,
        todos: List<Todo>? = null,
        todoDetailNeededIds: Set<String>? = null,
        todoMutationStartSeqs: Map<String, Long> = emptyMap(),
        todoHydrationStartSeqs: Map<String, Long>? = null,
        todoSnapshotCacheVersions: Map<String, Long>? = null,
        todoClosedCursors: List<TodoHistoryCursor>? = null,
        usage: TokenUsageSummary? = null,
        extensions: List<persona.core.contracts.api.HubExtension>? = null,
        extensionsFetchSeq: Long = 0L,
        extensionsAttempted: Boolean = extensions != null,
        extensionsLiveConfirmed: Boolean = extensions != null,
        extensionsLiveManagers: Set<String>? = null,
        extensionsLiveObsSeq: Long = 0L,
        extensionsListingObsSeq: Long = extensionsLiveObsSeq,
        extensionsCanInstall: Boolean? = null,
        extensionsMarketsEnabled: Boolean? = null,
        subscriptions: List<persona.core.contracts.api.SubscriptionSummaryLine>? = null,
        subscriptionsOwner: String? = null,
        subscriptionsByManager: Map<String, List<persona.core.contracts.api.SubscriptionSummaryLine>>? = null,
        fullMetrics: Map<String, persona.core.contracts.MachineMetrics>? = null,
        freshlyDecodedIds: Set<String>? = null,
        metricsUnsupported: Boolean = false,
        partialDashboardFailure: Boolean = false,
        requireTrackedOwners: Boolean = false,
    ) {
        metricsCacheForHubLocked(hubGen)
        // Request-level tracking validation: an untracked live dashboard (including empty or 404 unsupported)
        // must fail closed rather than claiming authoritative membership or clearing existing telemetry.
        val dashboardTracked = !requireTrackedOwners || onHasTrackedDashboardTelemetryLocked(dashboardOrderSeq)
        val effectiveMetricsUnsupported = metricsUnsupported && dashboardTracked
        val effectiveFullMetrics = if (dashboardTracked) fullMetrics else null
        val filteredFullMetrics = effectiveFullMetrics?.filterKeys { id ->
            onIsDashboardMachineOwnerContinuousLocked(id, dashboardOrderSeq, requireTrackedOwners)
        }
        val droppedMetricsForOwnership = effectiveFullMetrics != null && filteredFullMetrics != null &&
            filteredFullMetrics.size != effectiveFullMetrics.size
        val hadConcreteParityBefore = state.value.hubParity.extensions.any { !it.manager.isNullOrBlank() }
        val applyGlobalUnsupported = effectiveMetricsUnsupported && onCanApplyGlobalMetricsUnsupportedLocked(dashboardOrderSeq)
        val decodedIds = if (!effectiveMetricsUnsupported && filteredFullMetrics != null) {
            (freshlyDecodedIds ?: classifyAndRecordDashboardFetchLocked(hubGen, filteredFullMetrics))
                .filterTo(HashSet()) { it in filteredFullMetrics }
        } else {
            emptySet()
        }
        // If any manager returned a partial failure, any returned machine instance came from fallback cache,
        // or any row was filtered for mid-flight ownership change, treat membership as non-authoritative.
        val membershipAuthoritative = !effectiveMetricsUnsupported && filteredFullMetrics != null &&
            !droppedMetricsForOwnership &&
            !partialDashboardFailure &&
            (filteredFullMetrics.isEmpty() || decodedIds.size == filteredFullMetrics.size)
        val authoritativeHourIds = if (!effectiveMetricsUnsupported && filteredFullMetrics != null) {
            decodedIds.filterTo(HashSet()) { id ->
                onCanApplyDashboardHourForMachineLocked(id, dashboardOrderSeq)
            }
        } else {
            emptySet()
        }
        val authoritativeSampleIds = if (!effectiveMetricsUnsupported && filteredFullMetrics != null) {
            decodedIds.filterTo(HashSet()) { id ->
                onCanApplyDashboardSampleForMachineLocked(id, dashboardOrderSeq)
            }
        } else {
            emptySet()
        }
        val authoritativeUsageIds = if (!effectiveMetricsUnsupported && filteredFullMetrics != null) {
            decodedIds.filterTo(HashSet()) { id ->
                onCanApplyDashboardUsageForMachineLocked(id, dashboardOrderSeq)
            }
        } else {
            emptySet()
        }
        if (applyGlobalUnsupported) {
            resetMetricsHttpCacheLocked()
            onInvalidateMetricsHistoryLocked()
        } else if (effectiveMetricsUnsupported) {
            onDeferGlobalMetricsUnsupportedLocked(dashboardOrderSeq)
        } else if (filteredFullMetrics != null) {
            onRecordTelemetryOwnersLocked(filteredFullMetrics.keys)
            val prevMetrics = state.value.hubParity.machineMetrics
            val deferredEmptyHourClearIds = authoritativeHourIds.filterTo(HashSet()) { id ->
                filteredFullMetrics[id]?.points.isNullOrEmpty() &&
                    onHasNewerInFlightHourHistoryForMachineLocked(id, dashboardOrderSeq)
            }
            val nonEmptyHourUpdatedIds = decodedIds.filterTo(HashSet()) { id ->
                val incomingPts = filteredFullMetrics[id]?.points.orEmpty()
                incomingPts.isNotEmpty() && (
                    id in authoritativeHourIds ||
                        SpatialMachineTelemetryModel.hasStrictlyFresherPoints(
                            prevMetrics[id]?.points.orEmpty(),
                            incomingPts,
                        )
                    )
            }
            val omittedKnownIds = if (membershipAuthoritative) {
                buildSet {
                    addAll(prevMetrics.keys)
                    addAll(state.value.hubParity.machineLoads.keys)
                    addAll(state.value.machineTelemetry.historyByMachine.keys)
                }.filterTo(HashSet()) { it !in filteredFullMetrics }
            } else {
                emptySet()
            }
            onDashboardMetricsAppliedLocked(
                decodedIds,
                authoritativeHourIds,
                authoritativeSampleIds,
                authoritativeUsageIds,
                dashboardOrderSeq,
                membershipAuthoritative,
                deferredEmptyHourClearIds,
                nonEmptyHourUpdatedIds,
                omittedKnownIds,
            )
        }
        var lastReplacedTodoIds: Set<String> = emptySet()
        var lastUnversionedInvalidatedIds: Set<String> = emptySet()
        var lastSupersededDetailReadIds: Set<String> = emptySet()
        val liveTasksApi = activeTasksApiLocked()
        state.update { current ->
            val prev = current.hubParity
            val mergedMetrics = when {
                applyGlobalUnsupported -> emptyMap()
                !effectiveMetricsUnsupported && filteredFullMetrics != null -> buildMap(filteredFullMetrics.size) {
                    filteredFullMetrics.forEach { (id, incoming) ->
                        val existing = prev.machineMetrics[id]
                        val allowHour = id in authoritativeHourIds
                        val allowSample = id in authoritativeSampleIds
                        val allowUsage = id in authoritativeUsageIds
                        val canClearHour = allowHour && !onHasNewerInFlightHourHistoryForMachineLocked(id, dashboardOrderSeq)
                        val incomingLatest = incoming.latest
                        val existingLatest = existing?.latest
                        val timestampFresherSample = id in decodedIds &&
                            incomingLatest != null &&
                            existingLatest != null &&
                            incomingLatest.t > existingLatest.t
                        val timestampFresherHour = id in decodedIds &&
                            SpatialMachineTelemetryModel.hasStrictlyFresherPoints(
                                existing?.points.orEmpty(),
                                incoming.points,
                            )
                        val baseMerged = when {
                            canClearHour && allowSample -> SpatialMachineTelemetryModel.mergeFreshMetrics(
                                existing = existing,
                                incoming = incoming,
                                incomingPointsAreHour = true,
                                authoritativeDashboard = true,
                            )
                            allowHour && allowSample -> {
                                // A newer 1h history load is still in flight: clear latest=null immediately when
                                // authoritative so 6h/24h history without latest cannot trap obsolete loads, while
                                // still guarding empty 1h points against premature clearing.
                                val merged = SpatialMachineTelemetryModel.mergeFreshMetrics(
                                    existing = existing,
                                    incoming = incoming,
                                    incomingPointsAreHour = true,
                                    authoritativeDashboard = true,
                                )
                                val nextPoints = if (incoming.points.isEmpty()) {
                                    existing?.points.orEmpty()
                                } else {
                                    merged.points
                                }
                                merged.copy(points = nextPoints)
                            }
                            allowHour && timestampFresherSample -> {
                                val merged = SpatialMachineTelemetryModel.mergeFreshMetrics(
                                    existing = existing,
                                    incoming = incoming,
                                    incomingPointsAreHour = true,
                                    authoritativeDashboard = false,
                                )
                                val nextPoints = if (canClearHour && incoming.points.isEmpty()) emptyList() else merged.points
                                merged.copy(points = nextPoints)
                            }
                            allowHour -> {
                                // Newer telemetry already updated latest/loads; update only the 1h series.
                                val base = existing ?: incoming.copy(latest = null, usage = null, points = emptyList())
                                val nextPoints = when {
                                    incoming.points.isNotEmpty() -> SpatialMachineTelemetryModel.mergeFreshPoints(base.points, incoming.points)
                                    canClearHour -> emptyList()
                                    else -> base.points
                                }
                                base.copy(points = nextPoints)
                            }
                            allowSample -> SpatialMachineTelemetryModel.mergeFreshMetrics(
                                existing = existing,
                                incoming = incoming,
                                incomingPointsAreHour = timestampFresherHour,
                                authoritativeDashboard = true,
                            )
                            timestampFresherSample -> SpatialMachineTelemetryModel.mergeFreshMetrics(
                                existing = existing,
                                incoming = incoming,
                                incomingPointsAreHour = timestampFresherHour,
                                authoritativeDashboard = false,
                            )
                            timestampFresherHour -> existing?.copy(
                                // Only 1h sparkline points qualify as fresher: update points alone so an
                                // authoritatively cleared latest=null sample is never resurrected.
                                points = SpatialMachineTelemetryModel.mergeFreshPoints(existing.points, incoming.points),
                            )
                            else -> existing
                        }
                        val finalMerged = when {
                            baseMerged == null -> if (allowUsage && incoming.usage != null) {
                                incoming.copy(latest = null, points = emptyList())
                            } else {
                                null
                            }
                            allowUsage -> baseMerged.copy(usage = incoming.usage)
                            else -> baseMerged.copy(usage = existing?.usage)
                        }
                        if (finalMerged != null) put(id, finalMerged)
                    }
                    prev.machineMetrics.forEach { (id, existing) ->
                        val protectedByNewer = !membershipAuthoritative ||
                            !onCanOmitMachineInDashboardLocked(id, dashboardOrderSeq)
                        if (id !in filteredFullMetrics && protectedByNewer) {
                            put(id, existing)
                        }
                    }
                }
                else -> prev.machineMetrics
            }
            val mergedLoads = when {
                applyGlobalUnsupported -> emptyMap()
                !effectiveMetricsUnsupported && filteredFullMetrics != null -> buildMap(filteredFullMetrics.size) {
                    filteredFullMetrics.forEach { (id, incoming) ->
                        val existingLoad = prev.machineLoads[id]
                        val freshLoad = incoming.latest
                        val timestampFresherLoad = id in decodedIds &&
                            freshLoad != null &&
                            existingLoad != null &&
                            freshLoad.t > existingLoad.t
                        when {
                            id in authoritativeSampleIds && freshLoad != null ->
                                put(id, SpatialMachineTelemetryModel.mergeFreshLoad(existingLoad, freshLoad))
                            id in authoritativeSampleIds -> Unit
                            timestampFresherLoad -> put(id, freshLoad)
                            existingLoad != null -> put(id, existingLoad)
                        }
                    }
                    prev.machineLoads.forEach { (id, existingLoad) ->
                        val protectedByNewer = !membershipAuthoritative ||
                            !onCanOmitMachineInDashboardLocked(id, dashboardOrderSeq)
                        if (id !in filteredFullMetrics && protectedByNewer) {
                            put(id, existingLoad)
                        }
                    }
                }
                else -> prev.machineLoads
            }
            val nextTelemetry = when {
                applyGlobalUnsupported -> current.machineTelemetry.copy(
                    metricsUnsupported = true,
                    historyByMachine = emptyMap(),
                )
                !effectiveMetricsUnsupported && filteredFullMetrics != null -> {
                    val reconciledHistory = buildMap {
                        current.machineTelemetry.historyByMachine.forEach { (id, hist) ->
                            val protectedByNewer = !membershipAuthoritative ||
                                !onCanOmitMachineInDashboardLocked(id, dashboardOrderSeq)
                            val keepPresent = id in filteredFullMetrics || protectedByNewer
                            if (!keepPresent) return@forEach
                            val canClearHour = id in authoritativeHourIds && !onHasNewerInFlightHourHistoryForMachineLocked(id, dashboardOrderSeq)
                            val incomingHour = filteredFullMetrics[id]?.points.orEmpty()
                            val timestampFresherHistHour = id in decodedIds &&
                                hist.selectedRange == persona.core.contracts.MetricRange.Hour &&
                                !hist.unsupported &&
                                SpatialMachineTelemetryModel.hasStrictlyFresherPoints(hist.points, incomingHour)
                            val updated = if (id in authoritativeHourIds &&
                                hist.selectedRange == persona.core.contracts.MetricRange.Hour &&
                                (canClearHour || incomingHour.isNotEmpty())
                            ) {
                                val freshHour = mergedMetrics[id]?.points.orEmpty()
                                val nextPoints = if (freshHour.isNotEmpty()) {
                                    if (hist.unsupported) {
                                        freshHour
                                    } else {
                                        SpatialMachineTelemetryModel.mergeFreshPoints(hist.points, freshHour)
                                    }
                                } else {
                                    emptyList()
                                }
                                hist.copy(
                                    points = nextPoints,
                                    unsupported = false,
                                    error = null,
                                )
                            } else if (timestampFresherHistHour) {
                                hist.copy(
                                    points = SpatialMachineTelemetryModel.mergeFreshPoints(hist.points, incomingHour),
                                )
                            } else {
                                hist
                            }
                            put(id, updated)
                        }
                    }
                    val hasAuthoritativeDashboardResponse =
                        (filteredFullMetrics.isEmpty() && !partialDashboardFailure && !droppedMetricsForOwnership) ||
                            decodedIds.isNotEmpty()
                    current.machineTelemetry.copy(
                        metricsUnsupported = if (hasAuthoritativeDashboardResponse) false else current.machineTelemetry.metricsUnsupported,
                        historyByMachine = reconciledHistory,
                    )
                }
                else -> current.machineTelemetry
            }
            val prevById = if (todos != null) {
                buildMap<String, Todo>(prev.todos.size + current.todosWorkbench.historyTodos.size) {
                    current.todosWorkbench.historyTodos.forEach { put(it.id, it) }
                    prev.todos.forEach { put(it.id, it) }
                }
            } else {
                emptyMap()
            }
            val curDetailById = current.todosWorkbench.detailByTodoId
            val curDetailNeeded = current.todosWorkbench.detailNeededTodoIds
            val preservedPrevTodoIds = HashSet<String>()
            val hydratedNotesSurvivedIds = HashSet<String>()
            val replacedTodoIds = HashSet<String>()
            val unversionedInvalidatedIds = HashSet<String>()
            val nextTodos = if (todos != null) {
                val mapped = todos.mapNotNull { incoming ->
                    val prevRow = prevById[incoming.id]
                    val mutatedSinceStart =
                        onCurrentTodoMutationSeqLocked(incoming.id) != (todoMutationStartSeqs[incoming.id] ?: 0L)
                    // A row deleted locally after parity started must not be resurrected by the older snapshot.
                    if (prevRow == null && mutatedSinceStart) {
                        return@mapNotNull null
                    }
                    val staleAgainstLocalMutation = prevRow != null &&
                        mutatedSinceStart &&
                        !SpatialTodosModel.isNewerTodoRevision(incoming.updatedAt, prevRow.updatedAt)
                    val snapshotCacheVer = todoSnapshotCacheVersions?.get(incoming.id) ?: 0L
                    val currentApiCacheVer = liveTasksApi?.todoCacheVersion(incoming.id) ?: 0L
                    val hydratedCacheVer = onCurrentTodoHydratedCacheVersionLocked(incoming.id)
                    val hydratedSinceStart = todoHydrationStartSeqs != null &&
                        onCurrentTodoHydrationSeqLocked(incoming.id) != (todoHydrationStartSeqs[incoming.id] ?: 0L)
                    val parityNewerThanHydration = incoming.updatedAt.isNullOrBlank() &&
                        snapshotCacheVer > 0L &&
                        snapshotCacheVer > hydratedCacheVer &&
                        snapshotCacheVer >= currentApiCacheVer &&
                        (todoDetailNeededIds == null || incoming.id in todoDetailNeededIds)
                    val staleAgainstLocalHydration = prevRow != null &&
                        hydratedSinceStart &&
                        !SpatialTodosModel.isNewerTodoRevision(incoming.updatedAt, prevRow.updatedAt) &&
                        !parityNewerThanHydration
                    val staleAgainstApiCache = prevRow != null &&
                        snapshotCacheVer > 0L &&
                        currentApiCacheVer > snapshotCacheVer &&
                        !SpatialTodosModel.isNewerTodoRevision(incoming.updatedAt, prevRow.updatedAt)
                    val olderThanCurrent = prevRow != null &&
                        SpatialTodosModel.isOlderTodoRevision(incoming.updatedAt, prevRow.updatedAt)
                    val optimisticBaseline = optimisticDoneBaselines[incoming.id]
                    val unchangedOptimistic304 = prevRow != null &&
                        optimisticBaseline != null &&
                        incoming == optimisticBaseline &&
                        !(todoDetailNeededIds != null && incoming.id in todoDetailNeededIds && incoming.id !in curDetailNeeded)
                    if (staleAgainstLocalMutation ||
                        staleAgainstLocalHydration ||
                        staleAgainstApiCache ||
                        olderThanCurrent ||
                        unchangedOptimistic304
                    ) {
                        preservedPrevTodoIds.add(incoming.id)
                        prevRow
                    } else {
                        replacedTodoIds.add(incoming.id)
                        // Compare against the pre-optimistic authoritative baseline when an optimistic Done
                        // placeholder is active so an unchanged 304 parity never appears as a remote change.
                        val comparisonRow = optimisticDoneBaselines[incoming.id] ?: prevRow
                        val unversionedCacheChanged = incoming.updatedAt.isNullOrBlank() &&
                            incoming.itemType == "task" && (
                                comparisonRow == null ||
                                    incoming != comparisonRow ||
                                    (todoDetailNeededIds != null &&
                                        incoming.id in todoDetailNeededIds &&
                                        incoming.id !in curDetailNeeded)
                                )
                        if (unversionedCacheChanged) {
                            unversionedInvalidatedIds.add(incoming.id)
                        }
                        val loadedRev = curDetailById[incoming.id]?.loadedRevision
                        val hydratedAtSameRev = loadedRev != null &&
                            SpatialTodosModel.nonBlankRevisionsMatch(loadedRev, incoming.updatedAt) &&
                            incoming.id !in curDetailNeeded &&
                            prevRow != null &&
                            SpatialTodosModel.nonBlankRevisionsMatch(prevRow.updatedAt, incoming.updatedAt)
                        if (hydratedAtSameRev) {
                            hydratedNotesSurvivedIds.add(incoming.id)
                            if (incoming.notes != prevRow.notes) incoming.copy(notes = prevRow.notes) else incoming
                        } else {
                            incoming
                        }
                    }
                }
                // Preserve locally mutated/promoted primary rows omitted by an older in-flight parity snapshot.
                val incomingIds = todos.mapTo(HashSet(todos.size)) { it.id }
                val retainedPromoted = prev.todos.filter { prevRow ->
                    prevRow.id !in incomingIds &&
                        onCurrentTodoMutationSeqLocked(prevRow.id) != (todoMutationStartSeqs[prevRow.id] ?: 0L)
                }
                if (retainedPromoted.isEmpty()) {
                    mapped
                } else {
                    retainedPromoted.forEach { preservedPrevTodoIds.add(it.id) }
                    retainedPromoted + mapped
                }
            } else {
                prev.todos
            }
            val nextHistoryTodos = if (todos != null && current.todosWorkbench.historyTodos.isNotEmpty()) {
                val primaryIds = nextTodos.mapTo(HashSet(nextTodos.size)) { it.id }
                current.todosWorkbench.historyTodos.filterNot { it.id in primaryIds }
            } else {
                current.todosWorkbench.historyTodos
            }
            val supersededDetailReadIds = HashSet<String>()
            val newerAuthoritativeHydratedIds = HashSet<String>()
            val nextTodosWorkbench = if (todos != null) {
                val primaryIds = nextTodos.mapTo(HashSet(nextTodos.size)) { it.id }
                val liveIds = HashSet<String>(nextTodos.size + nextHistoryTodos.size).apply {
                    addAll(primaryIds)
                    nextHistoryTodos.forEach { add(it.id) }
                }
                val nextDetailNeeded = if (todoDetailNeededIds != null) {
                    buildSet {
                        // Retain detail-needed flags for rows remaining in closed history.
                        curDetailNeeded.forEach { id ->
                            if (id in liveIds && id !in primaryIds) add(id)
                        }
                        // Flag primary rows reported narrow unless hydrated notes actually survived reconciliation,
                        // and retain detail-needed state for locally fenced rows or rows with an active detail GET
                        // (retiring older detail state/GETs when a strictly newer authoritative hydrated row arrives).
                        for (row in nextTodos) {
                            val prevRow = prevById[row.id]
                            val newerAuthoritativeHydrated = row.id !in preservedPrevTodoIds &&
                                row.id !in todoDetailNeededIds &&
                                prevRow != null &&
                                SpatialTodosModel.isNewerTodoRevision(row.updatedAt, prevRow.updatedAt)
                            if (newerAuthoritativeHydrated) {
                                newerAuthoritativeHydratedIds.add(row.id)
                                if (curDetailById[row.id]?.loading == true) {
                                    supersededDetailReadIds.add(row.id)
                                }
                                continue
                            }
                            val detailLoadingForRow = row.id in curDetailNeeded && curDetailById[row.id]?.loading == true
                            if (row.id in preservedPrevTodoIds || detailLoadingForRow) {
                                if (row.id in curDetailNeeded) add(row.id)
                                continue
                            }
                            val alreadyLoadedAtRev = row.id in hydratedNotesSurvivedIds
                            if (row.id in todoDetailNeededIds && !alreadyLoadedAtRev) {
                                add(row.id)
                            }
                        }
                    }
                } else {
                    curDetailNeeded.filterTo(HashSet()) { it in liveIds }
                }
                val nextDetailById = buildMap {
                    for ((id, entry) in curDetailById) {
                        if (id !in liveIds) continue
                        if (id in preservedPrevTodoIds) {
                            put(id, entry)
                            continue
                        }
                        val row = nextTodos.firstOrNull { it.id == id }
                            ?: nextHistoryTodos.firstOrNull { it.id == id }
                        if (id in newerAuthoritativeHydratedIds && row != null) {
                            put(
                                id,
                                SpatialTodoDetailEntry(
                                    loading = false,
                                    loadedRevision = row.updatedAt.orEmpty(),
                                    error = null,
                                ),
                            )
                            continue
                        }
                        val revMoved = entry.loadedRevision != null &&
                            row != null &&
                            !SpatialTodosModel.revisionsMatch(entry.loadedRevision, row.updatedAt)
                        val lostHydration = entry.loadedRevision != null &&
                            id in primaryIds &&
                            id in nextDetailNeeded
                        if (revMoved || lostHydration) {
                            if (entry.loading) put(id, entry.copy(loadedRevision = null))
                        } else {
                            put(id, entry)
                        }
                    }
                }
                current.todosWorkbench.copy(
                    historyTodos = nextHistoryTodos,
                    detailNeededTodoIds = nextDetailNeeded,
                    detailByTodoId = nextDetailById,
                )
            } else if (nextHistoryTodos !== current.todosWorkbench.historyTodos) {
                current.todosWorkbench.copy(historyTodos = nextHistoryTodos)
            } else {
                current.todosWorkbench
            }
            lastReplacedTodoIds = replacedTodoIds
            lastUnversionedInvalidatedIds = unversionedInvalidatedIds
            lastSupersededDetailReadIds = supersededDetailReadIds
            current.copy(
                hubParity = HubParitySnapshot(
                    inboxItems = inboxItems ?: prev.inboxItems,
                    todos = nextTodos,
                    todoClosedCursors = todoClosedCursors ?: prev.todoClosedCursors,
                    directions = prev.directions,
                    tokenUsage = usage ?: prev.tokenUsage,
                    extensions = extensions ?: prev.extensions,
                    // R29-P1-8 / R32-P1-2: Require BOTH a successful listing AND live non-kept manager online
                    // verification before setting extensionsAuthoritative=true!
                    extensionsAuthoritative = when {
                        extensions != null && extensionsLiveConfirmed -> true
                        extensionsAttempted -> false
                        else -> prev.extensionsAuthoritative
                    },
                    extensionsCanInstall = extensionsCanInstall ?: prev.extensionsCanInstall,
                    extensionsMarketsEnabled = extensionsMarketsEnabled ?: prev.extensionsMarketsEnabled,
                    // R41-P2-4 / R42-P2-9 / R44-P2-7: Keep (subscriptions, subscriptionsOwner) atomically paired! Never
                    // relabel retained manager A subscriptions as manager B when B's summary fails, AND evict stale
                    // unknown-owner legacy summaries once explicit per-manager summaries arrive!
                    subscriptions = when {
                        subscriptions != null -> subscriptions
                        subscriptionsOwner != null && subscriptionsOwner != prev.subscriptionsOwner ->
                            emptyList()
                        subscriptionsByManager != null && subscriptionsByManager.isNotEmpty() && prev.subscriptionsOwner == null ->
                            emptyList()
                        else -> prev.subscriptions
                    },
                    subscriptionsOwner = when {
                        subscriptions != null -> subscriptionsOwner
                        subscriptionsOwner != null && subscriptionsOwner != prev.subscriptionsOwner ->
                            null
                        subscriptionsByManager != null && subscriptionsByManager.isNotEmpty() && prev.subscriptionsOwner == null ->
                            null
                        else -> prev.subscriptionsOwner
                    },
                    subscriptionsByManager = subscriptionsByManager ?: prev.subscriptionsByManager,
                    machineLoads = mergedLoads,
                    machineMetrics = mergedMetrics,
                    loading = false,
                    overviewData = if (todos != null && inboxItems != null && usage != null) {
                        OverviewData.Current
                    } else OverviewData.Incomplete,
                ),
                todosWorkbench = nextTodosWorkbench,
                machineTelemetry = nextTelemetry,
            )
        }
        // Relinquish optimistic setTodoDone ownership and invalidate in-flight unversioned detail GETs
        // outside state.update (never inside a retryable CAS transform or extension-only branch).
        if (lastReplacedTodoIds.isNotEmpty()) {
            lastReplacedTodoIds.forEach(optimisticDoneBaselines::remove)
        }
        if (lastUnversionedInvalidatedIds.isNotEmpty()) {
            lastUnversionedInvalidatedIds.forEach(onInvalidateTodoDetailReadLocked)
        }
        if (lastSupersededDetailReadIds.isNotEmpty()) {
            lastSupersededDetailReadIds.forEach(onCancelSupersededDetailReadLocked)
        }
        if (extensions != null && extensions.any { !it.manager.isNullOrBlank() } && !hadConcreteParityBefore) {
            // R50-P2-2: Notify Markets to bump `marketOwnerEpoch` the first time concrete-owner extension rows arrive
            // via parity (even when `/managers` discovery is unavailable!) so captured ownerless callbacks are fenced!
            onConcreteParityObservedLocked(hubGen)
        }
        if (extensions != null && extensionsLiveConfirmed) {
            onAuthoritativeExtensionsSyncedLocked(
                hubGen,
                extensions,
                extensionsFetchSeq,
                extensionsLiveManagers,
                extensionsLiveObsSeq,
                extensionsListingObsSeq,
            )
        }
    }

    private companion object {
        const val MAX_SEEN_CACHE_INSTANCES_PER_MACHINE = 8
    }

    /** Marks an Inbox item done or reopens it across active & done-history lists with optimistic feedback and rollback. */
    fun setInboxItemDone(itemId: String, done: Boolean) {
        if (itemId.isBlank()) return
        val hubGen: Long
        val inbox: InboxAssistantTransport?
        val isDemo: Boolean
        val activeScope: CoroutineScope
        val targetItem: InboxItemSummary
        var existedInMain = false
        var existedInHistory = false
        synchronized(hubStorageLock) {
            if (itemId in state.value.mutatingInboxIds ||
                itemId in state.value.inboxWorkbench.actingItemIds ||
                state.value.inboxWorkbench.bulkRunning
            ) return
            hubGen = currentGenLocked()
            inbox = activeInboxTransportLocked()
            isDemo = activeDemoHubLocked() != null && state.value.workspaceMode == WorkspaceMode.Demo
            activeScope = activeScopeLocked() ?: defaultScope
            val fromMain = state.value.hubParity.inboxItems.firstOrNull { it.id == itemId }
            val fromHistory = state.value.inboxDoneHistory.firstOrNull { it.id == itemId }
            existedInMain = fromMain != null
            existedInHistory = fromHistory != null
            targetItem = fromMain ?: fromHistory ?: return
            val optimisticItem = targetItem.copy(done = done, unread = if (done) false else targetItem.unread)
            state.update { current ->
                val updatedMain = if (existedInMain) {
                    current.hubParity.inboxItems.map { item -> if (item.id == itemId) optimisticItem else item }
                } else if (!done) {
                    listOf(optimisticItem) + current.hubParity.inboxItems
                } else {
                    current.hubParity.inboxItems
                }
                val updatedHistory = if (existedInHistory) {
                    if (!done) current.inboxDoneHistory.filterNot { it.id == itemId }
                    else current.inboxDoneHistory.map { item -> if (item.id == itemId) optimisticItem else item }
                } else {
                    current.inboxDoneHistory
                }
                current.copy(
                    hubParity = current.hubParity.copy(inboxItems = updatedMain),
                    inboxDoneHistory = updatedHistory,
                    mutatingInboxIds = if (isDemo) current.mutatingInboxIds else current.mutatingInboxIds + itemId,
                )
            }
        }
        if (isDemo) return
        val liveInbox = inbox ?: run {
            synchronized(hubStorageLock) {
                if (currentGenLocked() == hubGen) {
                    state.update { current ->
                        current.copy(mutatingInboxIds = current.mutatingInboxIds - itemId)
                    }
                }
            }
            return
        }
        val mgrCtx = targetItem.manager?.let(::RequestManager) ?: EmptyCoroutineContext
        activeScope.launch {
            runCatching { withContext(mgrCtx) { liveInbox.setDone(targetItem.hubId, done) } }
                .onSuccess {
                    synchronized(hubStorageLock) {
                        if (currentGenLocked() != hubGen) return@onSuccess
                        state.update { it.copy(mutatingInboxIds = it.mutatingInboxIds - itemId) }
                    }
                }
                .onFailure { err ->
                    if (err is CancellationException) throw err
                    synchronized(hubStorageLock) {
                        if (currentGenLocked() != hubGen) return@onFailure
                        state.update { current ->
                            val restoredMain = if (existedInMain) {
                                current.hubParity.inboxItems.map { if (it.id == itemId) targetItem else it }
                            } else {
                                current.hubParity.inboxItems.filterNot { it.id == itemId }
                            }
                            val restoredHistory = if (existedInHistory) {
                                if (current.inboxDoneHistory.any { it.id == itemId }) {
                                    current.inboxDoneHistory.map { if (it.id == itemId) targetItem else it }
                                } else {
                                    listOf(targetItem) + current.inboxDoneHistory
                                }
                            } else {
                                current.inboxDoneHistory
                            }
                            current.copy(
                                hubParity = current.hubParity.copy(inboxItems = restoredMain),
                                inboxDoneHistory = restoredHistory,
                                mutatingInboxIds = current.mutatingInboxIds - itemId,
                                bannerNotice = SpatialErrorFormatting.formatUserFacingError(err, current.selectedLanguageTag),
                            )
                        }
                    }
                }
        }
    }

    /** Creates a new To-do item from the native spatial To-dos workbench. */
    fun createTodo(title: String) {
        val trimmed = title.trim()
        if (trimmed.isEmpty()) return
        val hubGen: Long
        val tasks: TasksApi?
        val isDemo: Boolean
        val activeScope: CoroutineScope
        synchronized(hubStorageLock) {
            if (state.value.creatingTodo) return
            hubGen = currentGenLocked()
            tasks = activeTasksApiLocked()
            isDemo = activeDemoHubLocked() != null && state.value.workspaceMode == WorkspaceMode.Demo
            activeScope = activeScopeLocked() ?: defaultScope
            if (isDemo) {
                val nowIso = Instant.now().toString()
                val localTodo = Todo(
                    id = "demo-todo-${UUID.randomUUID()}",
                    title = trimmed,
                    createdAt = nowIso,
                    updatedAt = nowIso,
                )
                state.update { current ->
                    current.copy(hubParity = current.hubParity.copy(todos = listOf(localTodo) + current.hubParity.todos))
                }
                return
            }
            if (tasks == null) return
            state.update { it.copy(creatingTodo = true) }
        }
        val liveTasks = tasks ?: return
        activeScope.launch {
            runCatching { liveTasks.createTodo(title = trimmed) }
                .onSuccess { created ->
                    synchronized(hubStorageLock) {
                        if (currentGenLocked() != hubGen) return@onSuccess
                        onNoteTodoMutatedLocked(created.id)
                        val needsDetail = liveTasks.todoNeedsDetail(created)
                        state.update { current ->
                            val withoutDup = current.hubParity.todos.filterNot { it.id == created.id }
                            current.copy(
                                creatingTodo = false,
                                hubParity = current.hubParity.copy(todos = listOf(created) + withoutDup),
                                todosWorkbench = if (needsDetail) {
                                    current.todosWorkbench.copy(
                                        detailNeededTodoIds = current.todosWorkbench.detailNeededTodoIds + created.id,
                                    )
                                } else {
                                    current.todosWorkbench
                                },
                            )
                        }
                    }
                }
                .onFailure { err ->
                    if (err is CancellationException) throw err
                    synchronized(hubStorageLock) {
                        if (currentGenLocked() != hubGen) return@onFailure
                        state.update { current ->
                            current.copy(
                                creatingTodo = false,
                                bannerNotice = SpatialErrorFormatting.formatUserFacingError(err, current.selectedLanguageTag),
                            )
                        }
                    }
                }
        }
    }

    /** Completes or reopens a To-do (primary or paged-in history) with optimistic feedback and error rollback on Live hubs. */
    fun setTodoDone(todoId: String, done: Boolean) {
        if (todoId.isBlank()) return
        val hubGen: Long
        val tasks: TasksApi?
        val isDemo: Boolean
        val activeScope: CoroutineScope
        val previousTodo: Todo
        val optimistic: Todo
        val wasHistoryOnly: Boolean
        val previousDetailNeeded: Boolean
        val previousDetailEntry: SpatialTodoDetailEntry?
        val startInvalidationGen: Long
        synchronized(hubStorageLock) {
            if (todoId in state.value.mutatingTodoIds || todoId in state.value.todosWorkbench.mutatingTodoIds) return
            hubGen = currentGenLocked()
            tasks = activeTasksApiLocked()
            isDemo = activeDemoHubLocked() != null && state.value.workspaceMode == WorkspaceMode.Demo
            activeScope = activeScopeLocked() ?: defaultScope
            val mainHit = state.value.hubParity.todos.firstOrNull { it.id == todoId }
            val historyHit = if (mainHit == null) {
                state.value.todosWorkbench.historyTodos.firstOrNull { it.id == todoId }
            } else {
                null
            }
            previousTodo = mainHit ?: historyHit ?: return
            wasHistoryOnly = mainHit == null
            previousDetailNeeded = todoId in state.value.todosWorkbench.detailNeededTodoIds ||
                (tasks != null && tasks.todoNeedsDetail(previousTodo))
            previousDetailEntry = state.value.todosWorkbench.detailByTodoId[todoId]
            startInvalidationGen = onCurrentTodoInvalidationGenLocked(todoId)
            val nowIso = Instant.now().toString()
            optimistic = previousTodo.copy(
                doneAt = if (done) nowIso else null,
                updatedAt = if (isDemo) nowIso else previousTodo.updatedAt,
                reopenedAt = if (!done) nowIso else previousTodo.reopenedAt,
            )
            if (!isDemo) {
                optimisticDoneBaselines[todoId] = previousTodo
            }
            state.update { current ->
                val nextPrimary: List<Todo>
                val nextHistory: List<Todo>
                if (!wasHistoryOnly) {
                    nextPrimary = current.hubParity.todos.map { if (it.id == todoId) optimistic else it }
                    nextHistory = current.todosWorkbench.historyTodos
                } else if (!done) {
                    nextHistory = current.todosWorkbench.historyTodos.filterNot { it.id == todoId }
                    nextPrimary = listOf(optimistic) + current.hubParity.todos.filterNot { it.id == todoId }
                } else {
                    nextPrimary = current.hubParity.todos
                    nextHistory = current.todosWorkbench.historyTodos.map { if (it.id == todoId) optimistic else it }
                }
                current.copy(
                    hubParity = current.hubParity.copy(todos = nextPrimary),
                    todosWorkbench = current.todosWorkbench.copy(historyTodos = nextHistory),
                    mutatingTodoIds = if (isDemo) current.mutatingTodoIds else current.mutatingTodoIds + todoId,
                )
            }
        }
        if (isDemo) return
        fun restoreTodoUnderLock(errorNotice: String? = null) {
            val stillOptimistic = optimisticDoneBaselines.remove(todoId) != null
            state.update { current ->
                val currentRow = current.hubParity.todos.firstOrNull { it.id == todoId }
                    ?: current.todosWorkbench.historyTodos.firstOrNull { it.id == todoId }
                val supersededByNewer = currentRow != null &&
                    SpatialTodosModel.isNewerTodoRevision(currentRow.updatedAt, previousTodo.updatedAt)
                // Never roll back once optimistic ownership was relinquished (even if a later snapshot removed the row)
                // or once a newer authoritative revision superseded the optimistic placeholder.
                val nextState = if (!stillOptimistic || supersededByNewer) {
                    current.copy(mutatingTodoIds = current.mutatingTodoIds - todoId)
                } else {
                    // Restore completion fields while retaining any same-revision detail/title updates hydrated during flight.
                    val restoredRow = if (currentRow != null) {
                        currentRow.copy(
                            doneAt = previousTodo.doneAt,
                            reopenedAt = previousTodo.reopenedAt,
                            updatedAt = previousTodo.updatedAt,
                        )
                    } else {
                        previousTodo
                    }
                    val alreadyHydratedNow = current.todosWorkbench.detailByTodoId[todoId]?.loadedRevision != null &&
                        todoId !in current.todosWorkbench.detailNeededTodoIds
                    val restoredDetailNeeded = if (previousDetailNeeded && !alreadyHydratedNow) {
                        current.todosWorkbench.detailNeededTodoIds + todoId
                    } else {
                        current.todosWorkbench.detailNeededTodoIds
                    }
                    val restoredDetailById = if (todoId !in current.todosWorkbench.detailByTodoId && previousDetailEntry != null) {
                        current.todosWorkbench.detailByTodoId + (todoId to previousDetailEntry.copy(loading = false))
                    } else {
                        current.todosWorkbench.detailByTodoId
                    }
                    if (wasHistoryOnly) {
                        val restoredHistory = (current.todosWorkbench.historyTodos.filterNot { it.id == todoId } + restoredRow)
                            .sortedByDescending { it.done?.toEpochMilli() ?: it.updated?.toEpochMilli() ?: Long.MIN_VALUE }
                        current.copy(
                            mutatingTodoIds = current.mutatingTodoIds - todoId,
                            hubParity = current.hubParity.copy(
                                todos = current.hubParity.todos.filterNot { it.id == todoId },
                            ),
                            todosWorkbench = current.todosWorkbench.copy(
                                historyTodos = restoredHistory,
                                detailNeededTodoIds = restoredDetailNeeded,
                                detailByTodoId = restoredDetailById,
                            ),
                        )
                    } else {
                        current.copy(
                            mutatingTodoIds = current.mutatingTodoIds - todoId,
                            hubParity = current.hubParity.copy(
                                todos = current.hubParity.todos.map { if (it.id == todoId) restoredRow else it },
                            ),
                            todosWorkbench = current.todosWorkbench.copy(
                                detailNeededTodoIds = restoredDetailNeeded,
                                detailByTodoId = restoredDetailById,
                            ),
                        )
                    }
                }
                if (errorNotice != null) nextState.copy(bannerNotice = errorNotice) else nextState
            }
        }
        val liveTasks = tasks ?: run {
            synchronized(hubStorageLock) {
                if (currentGenLocked() == hubGen) {
                    restoreTodoUnderLock()
                }
            }
            return
        }
        activeScope.launch {
            runCatching { liveTasks.patchTodoChecked(id = todoId, done = done) }
                .onSuccess { outcome ->
                    val updated = outcome.todo
                    synchronized(hubStorageLock) {
                        if (currentGenLocked() != hubGen) return@onSuccess
                        val currentRowBefore = state.value.hubParity.todos.firstOrNull { it.id == todoId }
                            ?: state.value.todosWorkbench.historyTodos.firstOrNull { it.id == todoId }
                        val lostOwnershipAndRemoved = currentRowBefore == null && todoId !in optimisticDoneBaselines
                        if (lostOwnershipAndRemoved) {
                            state.update { current -> current.copy(mutatingTodoIds = current.mutatingTodoIds - todoId) }
                            return@onSuccess
                        }
                        val floorUpdatedAt = if (currentRowBefore != null &&
                            SpatialTodosModel.isNewerTodoRevision(currentRowBefore.updatedAt, previousTodo.updatedAt)
                        ) {
                            currentRowBefore.updatedAt
                        } else {
                            previousTodo.updatedAt
                        }
                        val invalidatedUnversioned = updated.updatedAt.isNullOrBlank() &&
                            onCurrentTodoInvalidationGenLocked(todoId) != startInvalidationGen
                        val supersededAfterAccept = updated.updatedAt.isNullOrBlank() &&
                            outcome.committedCacheVersion > 0L &&
                            liveTasks.todoCacheVersion(todoId) > outcome.committedCacheVersion
                        val staleResponse = !outcome.accepted ||
                            invalidatedUnversioned ||
                            supersededAfterAccept ||
                            SpatialTodosModel.isOlderTodoRevision(updated.updatedAt, floorUpdatedAt)
                        if (staleResponse) {
                            restoreTodoUnderLock()
                            return@onSuccess
                        }
                        optimisticDoneBaselines.remove(todoId)
                        onNoteTodoMutatedLocked(todoId)
                        if (updated.updatedAt.isNullOrBlank()) {
                            onInvalidateTodoDetailReadLocked(todoId)
                        }
                        val stillNeedsDetail = liveTasks.todoNeedsDetail(updated)
                        state.update { current ->
                            val existingDetail = current.todosWorkbench.detailByTodoId[todoId]
                            val hydratedBaseRow = currentRowBefore ?: previousTodo
                            val hydratedAtSameRev = existingDetail?.loadedRevision != null &&
                                SpatialTodosModel.nonBlankRevisionsMatch(existingDetail.loadedRevision, updated.updatedAt) &&
                                todoId !in current.todosWorkbench.detailNeededTodoIds &&
                                SpatialTodosModel.nonBlankRevisionsMatch(hydratedBaseRow.updatedAt, updated.updatedAt)
                            val effectiveUpdated = if (hydratedAtSameRev && updated.notes != hydratedBaseRow.notes) {
                                updated.copy(notes = hydratedBaseRow.notes)
                            } else {
                                updated
                            }
                            val keepInHistory = wasHistoryOnly && effectiveUpdated.isDone
                            val nextPrimary = if (keepInHistory) {
                                current.hubParity.todos.filterNot { it.id == todoId }
                            } else if (current.hubParity.todos.any { it.id == todoId }) {
                                current.hubParity.todos.map { if (it.id == todoId) effectiveUpdated else it }
                            } else {
                                listOf(effectiveUpdated) + current.hubParity.todos
                            }
                            val nextHistory = if (keepInHistory) {
                                (current.todosWorkbench.historyTodos.filterNot { it.id == todoId } + effectiveUpdated)
                                    .sortedByDescending { it.done?.toEpochMilli() ?: it.updated?.toEpochMilli() ?: Long.MIN_VALUE }
                            } else {
                                current.todosWorkbench.historyTodos.filterNot { it.id == todoId }
                            }
                            val nextDetailNeeded = if (stillNeedsDetail) {
                                current.todosWorkbench.detailNeededTodoIds + todoId
                            } else {
                                current.todosWorkbench.detailNeededTodoIds
                            }
                            val nextDetailById = if (stillNeedsDetail && existingDetail != null) {
                                if (existingDetail.loading || existingDetail.error != null) {
                                    current.todosWorkbench.detailByTodoId + (todoId to existingDetail.copy(loadedRevision = null))
                                } else {
                                    current.todosWorkbench.detailByTodoId - todoId
                                }
                            } else {
                                current.todosWorkbench.detailByTodoId
                            }
                            current.copy(
                                mutatingTodoIds = current.mutatingTodoIds - todoId,
                                hubParity = current.hubParity.copy(todos = nextPrimary),
                                todosWorkbench = current.todosWorkbench.copy(
                                    historyTodos = nextHistory,
                                    detailNeededTodoIds = nextDetailNeeded,
                                    detailByTodoId = nextDetailById,
                                ),
                            )
                        }
                    }
                }
                .onFailure { err ->
                    if (err is CancellationException) throw err
                    synchronized(hubStorageLock) {
                        if (currentGenLocked() != hubGen) return@onFailure
                        val notice = SpatialErrorFormatting.formatUserFacingError(err, state.value.selectedLanguageTag)
                        restoreTodoUnderLock(errorNotice = notice)
                    }
                }
        }
    }

    /** Retries a failed task To-do on the Live hub. */
    fun retryTodoTask(todoId: String) {
        if (todoId.isBlank()) return
        val hubGen: Long
        val tasks: TasksApi?
        val activeScope: CoroutineScope
        val startInvalidationGen: Long
        synchronized(hubStorageLock) {
            if (todoId in state.value.mutatingTodoIds) return
            hubGen = currentGenLocked()
            tasks = activeTasksApiLocked() ?: return
            activeScope = activeScopeLocked() ?: defaultScope
            startInvalidationGen = onCurrentTodoInvalidationGenLocked(todoId)
            state.update { it.copy(mutatingTodoIds = it.mutatingTodoIds + todoId) }
        }
        val liveTasks = tasks ?: return
        activeScope.launch {
            runCatching { liveTasks.retryTask(todoId) }
                .onSuccess { updated ->
                    synchronized(hubStorageLock) {
                        if (currentGenLocked() != hubGen) return@onSuccess
                        val currentRowBefore = state.value.hubParity.todos.firstOrNull { it.id == todoId }
                            ?: state.value.todosWorkbench.historyTodos.firstOrNull { it.id == todoId }
                        val invalidatedUnversioned = updated.updatedAt.isNullOrBlank() &&
                            onCurrentTodoInvalidationGenLocked(todoId) != startInvalidationGen
                        if (invalidatedUnversioned ||
                            (currentRowBefore != null && SpatialTodosModel.isOlderTodoRevision(updated.updatedAt, currentRowBefore.updatedAt))
                        ) {
                            state.update { current -> current.copy(mutatingTodoIds = current.mutatingTodoIds - todoId) }
                            return@onSuccess
                        }
                        onNoteTodoMutatedLocked(todoId)
                        optimisticDoneBaselines.remove(todoId)
                        if (updated.updatedAt.isNullOrBlank()) {
                            onInvalidateTodoDetailReadLocked(todoId)
                        }
                        val stillNeedsDetail = liveTasks.todoNeedsDetail(updated)
                        state.update { current ->
                            val existingDetail = current.todosWorkbench.detailByTodoId[todoId]
                            val hydratedAtSameRev = existingDetail?.loadedRevision != null &&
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
                            val inHistory = current.todosWorkbench.historyTodos.any { it.id == todoId }
                            val nextPrimary = when {
                                inPrimary -> current.hubParity.todos.map { if (it.id == todoId) effectiveUpdated else it }
                                inHistory && !effectiveUpdated.isDone -> listOf(effectiveUpdated) + current.hubParity.todos
                                else -> current.hubParity.todos
                            }
                            val nextHistory = when {
                                inHistory && !effectiveUpdated.isDone -> current.todosWorkbench.historyTodos.filterNot { it.id == todoId }
                                inHistory -> current.todosWorkbench.historyTodos.map { if (it.id == todoId) effectiveUpdated else it }
                                else -> current.todosWorkbench.historyTodos
                            }
                            val nextDetailNeeded = if (stillNeedsDetail) {
                                current.todosWorkbench.detailNeededTodoIds + todoId
                            } else {
                                current.todosWorkbench.detailNeededTodoIds
                            }
                            val nextDetailById = if (stillNeedsDetail && existingDetail != null) {
                                if (existingDetail.loading || existingDetail.error != null) {
                                    current.todosWorkbench.detailByTodoId + (todoId to existingDetail.copy(loadedRevision = null))
                                } else {
                                    current.todosWorkbench.detailByTodoId - todoId
                                }
                            } else {
                                current.todosWorkbench.detailByTodoId
                            }
                            current.copy(
                                mutatingTodoIds = current.mutatingTodoIds - todoId,
                                hubParity = current.hubParity.copy(todos = nextPrimary),
                                todosWorkbench = current.todosWorkbench.copy(
                                    historyTodos = nextHistory,
                                    detailNeededTodoIds = nextDetailNeeded,
                                    detailByTodoId = nextDetailById,
                                ),
                            )
                        }
                    }
                }
                .onFailure { err ->
                    if (err is CancellationException) throw err
                    synchronized(hubStorageLock) {
                        if (currentGenLocked() != hubGen) return@onFailure
                        state.update { current ->
                            current.copy(
                                mutatingTodoIds = current.mutatingTodoIds - todoId,
                                bannerNotice = SpatialErrorFormatting.formatUserFacingError(err, current.selectedLanguageTag),
                            )
                        }
                    }
                }
        }
    }

    /** Starts a fresh Assistant conversation via the Hub (or DemoHub) and switches straight into it. */
    fun createNewAssistantChat(expectedHubGen: Long? = null) {
        val hubGen: Long
        val inbox: InboxAssistantTransport?
        val demo: DemoHub?
        val chatTransport: ChatTransport?
        val activeScope: CoroutineScope
        synchronized(hubStorageLock) {
            if (state.value.creatingAssistantChat) return
            hubGen = currentGenLocked()
            if (expectedHubGen != null && hubGen != expectedHubGen) return
            inbox = activeInboxTransportLocked()
            demo = activeDemoHubLocked()
            chatTransport = activeChatTransportLocked()
            activeScope = activeScopeLocked() ?: defaultScope
            if (inbox == null && demo == null) return
            state.update { it.copy(creatingAssistantChat = true) }
        }
        activeScope.launch {
            val result = runCatching {
                val payload = if (demo != null) demo.createConversation(main = false) else inbox!!.createConversation(main = false)
                val decoded = payload["session"]?.let { el ->
                    runCatching { JsonCodec.decodeFromJsonElement<Session>(el) }.getOrNull()
                }
                decoded ?: run {
                    val refreshed = chatTransport?.sessions().orEmpty()
                    refreshed.firstOrNull { it.assistant && it.sessionId != state.value.mainAssistantSessionId }
                        ?: refreshed.firstOrNull { it.assistant }
                }
            }
            result.onSuccess { created ->
                var selectedKey: SessionKey? = null
                var previousKey: SessionKey? = null
                synchronized(hubStorageLock) {
                    if (currentGenLocked() != hubGen) return@onSuccess
                    previousKey = state.value.activeAssistantSession?.key ?: state.value.selectedAssistantSessionKey
                    state.update { current ->
                        if (created == null) {
                            current.copy(creatingAssistantChat = false)
                        } else {
                            selectedKey = created.key
                            val nextSessions = listOf(created) + current.sessions.filterNot { it.key == created.key }
                            current.copy(
                                creatingAssistantChat = false,
                                sessions = nextSessions,
                                primaryDestination = PrimaryDestination.Assistant,
                                selectedAssistantSessionKey = created.key,
                                settingsOpen = false,
                                activeWebDestination = null,
                                forceWebParity = false,
                            )
                        }
                    }
                }
                selectedKey?.let { key ->
                    onSelectAssistantSession(key, hubGen, previousKey?.takeIf { it != key })
                }
            }.onFailure { err ->
                if (err is CancellationException) throw err
                synchronized(hubStorageLock) {
                    if (currentGenLocked() != hubGen) return@onFailure
                    state.update { current ->
                        current.copy(
                            creatingAssistantChat = false,
                            bannerNotice = SpatialErrorFormatting.formatUserFacingError(err, current.selectedLanguageTag),
                        )
                    }
                }
            }
        }
    }

    /** Loads full bytes for a lazy chat image item through the active [ChatTransport], guarded by hub generation. */
    suspend fun loadChatImage(
        sessionKey: SessionKey,
        itemId: String,
        expectedHubGen: Long? = null,
    ): ByteArray? {
        if (itemId.isBlank()) return null
        val (hubGen, transport) = synchronized(hubStorageLock) {
            if (expectedHubGen != null && currentGenLocked() != expectedHubGen) return null
            currentGenLocked() to activeChatTransportLocked()
        }
        val activeTransport = transport ?: return null
        val bytes = runCatching { activeTransport.image(sessionKey, itemId) }.getOrNull() ?: return null
        if (!isCurrentHubGen(hubGen)) return null
        return bytes.takeIf { it.isNotEmpty() }
    }

    /**
     * Searches assistant conversation history via `HttpAssistantManagement.searchChats` on Live hubs,
     * falling back cleanly to local assistant session search in Demo mode.
     */
    suspend fun searchAssistantChats(
        query: String,
        limit: Int = 20,
        expectedHubGen: Long? = null,
    ): List<persona.core.contracts.api.AssistantSearchResult> {
        val trimmed = query.trim()
        if (trimmed.length < 2) return emptyList()
        val hubGen: Long
        val connection: OkHttpHubConnection?
        val token: String?
        val baseUrl: String?
        val isDemo: Boolean
        synchronized(hubStorageLock) {
            if (expectedHubGen != null && currentGenLocked() != expectedHubGen) return emptyList()
            hubGen = currentGenLocked()
            connection = activeLiveConnectionLocked()
            token = activeTokenLocked()
            baseUrl = connection?.route?.value?.endpoint?.url ?: activeHubUrlLocked()
            isDemo = activeDemoHubLocked() != null && connection == null
        }
        if (isDemo) {
            val needle = trimmed.lowercase()
            return synchronized(hubStorageLock) {
                if (currentGenLocked() != hubGen) return emptyList()
                state.value.assistantSessions.mapNotNull { session ->
                    val titleHit = session.displayTitle.lowercase().contains(needle)
                    val bodyHit = session.lastText?.lowercase()?.contains(needle) == true
                    if (!titleHit && !bodyHit) return@mapNotNull null
                    persona.core.contracts.api.AssistantSearchResult(
                        sessionId = session.sessionId,
                        machineId = session.machineId,
                        title = session.displayTitle,
                        main = session.sessionId == state.value.mainAssistantSessionId,
                        updatedAt = session.updatedAt,
                        titleMatch = titleHit,
                        hits = if (bodyHit && !titleHit) {
                            listOf(
                                persona.core.contracts.api.AssistantSearchHit(
                                    snippet = session.lastText.orEmpty().trim().take(120),
                                ),
                            )
                        } else {
                            emptyList()
                        },
                    )
                }.take(limit.coerceIn(1, 50))
            }
        }
        if (connection == null || token == null || baseUrl == null) return emptyList()
        val answer = runCatching {
            HttpAssistantManagement(
                baseUrl = baseUrl,
                token = token,
                client = connection.http.client,
                isCurrent = { isCurrentLiveConnection(hubGen, connection) },
            ).searchChats(trimmed, limit)
        }.getOrNull() ?: return emptyList()
        if (!isCurrentLiveConnection(hubGen, connection)) return emptyList()
        return answer.results
    }

    /** Loads recent messages and checked mail reply metadata for an expanded Inbox item, fenced by per-item sequence. */
    fun loadInboxThread(itemId: String, feedId: String? = null, expectedHubGen: Long? = null) {
        if (itemId.isBlank()) return
        val hubGen: Long
        val transport: InboxAssistantTransport?
        val isDemo: Boolean
        val activeScope: CoroutineScope
        val itemSummary: InboxItemSummary?
        val seq: Long
        synchronized(hubStorageLock) {
            hubGen = currentGenLocked()
            if (expectedHubGen != null && hubGen != expectedHubGen) return
            transport = activeInboxTransportLocked()
            isDemo = activeDemoHubLocked() != null && activeLiveConnectionLocked() == null
            activeScope = activeScopeLocked() ?: defaultScope
            itemSummary = state.value.hubParity.inboxItems.firstOrNull { it.id == itemId }
                ?: state.value.inboxDoneHistory.firstOrNull { it.id == itemId }
            inboxThreadJobs.remove(itemId)?.cancel()
            seq = (inboxThreadSeq[itemId] ?: 0L) + 1L
            inboxThreadSeq[itemId] = seq
            state.update { current ->
                val prev = current.inboxThreads[itemId] ?: SpatialInboxThreadState()
                current.copy(
                    inboxThreads = current.inboxThreads + (
                        itemId to prev.copy(
                            loading = true,
                            loadError = null,
                            mailReplyTarget = prev.mailReplyTarget ?: itemSummary?.mailReplyTarget,
                        )
                    ),
                )
            }
        }
        if (isDemo || transport == null) {
            state.update { current ->
                val item = current.hubParity.inboxItems.firstOrNull { it.id == itemId }
                    ?: current.inboxDoneHistory.firstOrNull { it.id == itemId }
                val existing = current.inboxThreads[itemId]?.messages.orEmpty()
                val seeded = if (existing.isNotEmpty()) existing else listOfNotNull(
                    item?.preview?.takeIf(String::isNotBlank)?.let { body ->
                        InboxThreadMessage(
                            id = "demo-$itemId",
                            sender = item.sender?.takeIf(String::isNotBlank) ?: item.source,
                            text = body,
                            ts = item.updatedAt,
                        )
                    },
                )
                current.copy(
                    inboxThreads = current.inboxThreads + (
                        itemId to SpatialInboxThreadState(messages = seeded, loading = false, loadError = null)
                    ),
                )
            }
            return
        }
        val effectiveFeedId = feedId?.takeIf(String::isNotBlank) ?: itemSummary?.feedId?.takeIf(String::isNotBlank)
        val hubItemId = itemSummary?.hubId ?: itemId.substringBefore('\u001F')
        val manager = itemSummary?.manager
        val mgrCtx = manager?.let(::RequestManager) ?: EmptyCoroutineContext
        val job = activeScope.launch {
            val result = runCatching {
                withContext(mgrCtx) {
                    val root = if (!effectiveFeedId.isNullOrBlank()) {
                        transport.messages(effectiveFeedId, around = null, before = null, after = null)
                    } else {
                        transport.item(hubItemId)
                    }
                    val messages = SpatialParityCodecs.parseInboxThreadMessages(root)
                    val target = SpatialParityCodecs.parseMailReplyTarget(root) ?: itemSummary?.mailReplyTarget
                    messages to target
                }
            }
            val err = result.exceptionOrNull()
            if (err is CancellationException) throw err
            synchronized(hubStorageLock) {
                if (!isCurrentHubGen(hubGen) || inboxThreadSeq[itemId] != seq) return@launch
                inboxThreadJobs.remove(itemId)
                state.update { current ->
                    val prev = current.inboxThreads[itemId] ?: SpatialInboxThreadState()
                    val next = if (result.isSuccess) {
                        val (msgs, target) = result.getOrThrow()
                        prev.copy(
                            messages = msgs,
                            loading = false,
                            loadError = null,
                            mailReplyTarget = target ?: prev.mailReplyTarget,
                        )
                    } else {
                        prev.copy(
                            loading = false,
                            loadError = SpatialErrorFormatting.formatUserFacingError(err!!, current.selectedLanguageTag),
                        )
                    }
                    current.copy(inboxThreads = current.inboxThreads + (itemId to next))
                }
            }
        }
        synchronized(hubStorageLock) {
            if (isCurrentHubGen(hubGen) && inboxThreadSeq[itemId] == seq) {
                inboxThreadJobs[itemId] = job
            } else {
                job.cancel()
            }
        }
    }

    /**
     * Replies inline to an Inbox item via `POST /api/v1/inbox/{id}/reply` (passing only `itemId` per contract)
     * or checked `replyMail` with `MailReplyTarget` for mail items. Preserves the draft on failure and merges
     * the server-returned Inbox item status on success.
     */
    fun replyToInboxItem(itemId: String, feedId: String? = null, rawText: String) {
        val text = rawText.trim()
        if (itemId.isBlank() || text.isEmpty()) return
        val clientId = java.util.UUID.randomUUID().toString()
        val optimisticMsg = InboxThreadMessage(id = "local-$clientId", sender = "", text = text, ts = Instant.now().toString())
        val hubGen: Long
        val transport: InboxAssistantTransport?
        val isDemo: Boolean
        val activeScope: CoroutineScope
        val itemSummary: InboxItemSummary?
        val mailTarget: MailReplyTarget?
        val isMailItem: Boolean
        synchronized(hubStorageLock) {
            if (state.value.inboxThreads[itemId]?.replying == true) return
            hubGen = currentGenLocked()
            transport = activeInboxTransportLocked()
            isDemo = activeDemoHubLocked() != null && activeLiveConnectionLocked() == null
            activeScope = activeScopeLocked() ?: defaultScope
            itemSummary = state.value.hubParity.inboxItems.firstOrNull { it.id == itemId }
                ?: state.value.inboxDoneHistory.firstOrNull { it.id == itemId }
            val existingThread = state.value.inboxThreads[itemId]
            mailTarget = existingThread?.mailReplyTarget ?: itemSummary?.mailReplyTarget
            isMailItem = itemSummary?.source?.equals("mail", ignoreCase = true) == true
            if (!isDemo && transport != null && isMailItem && mailTarget == null) {
                // Mail items require a verified MailReplyTarget so collection cannot redirect replies to a newer UID.
                state.update { current ->
                    val prev = current.inboxThreads[itemId] ?: SpatialInboxThreadState()
                    current.copy(
                        inboxThreads = current.inboxThreads + (
                            itemId to prev.copy(
                                replyError = SpatialErrorFormatting.formatUserFacingError(
                                    persona.core.contracts.api.MailReplyTargetChanged(),
                                    current.selectedLanguageTag,
                                ),
                                failedReplyText = text,
                            )
                        ),
                    )
                }
                return
            }
            // Cancel any older thread fetch so it cannot clobber the optimistic reply.
            inboxThreadJobs.remove(itemId)?.cancel()
            inboxThreadSeq[itemId] = (inboxThreadSeq[itemId] ?: 0L) + 1L
            state.update { current ->
                val prev = current.inboxThreads[itemId] ?: SpatialInboxThreadState()
                current.copy(
                    inboxThreads = current.inboxThreads + (
                        itemId to prev.copy(
                            messages = prev.messages + optimisticMsg,
                            replying = !isDemo && transport != null,
                            replyError = null,
                            failedReplyText = null,
                        )
                    ),
                )
            }
        }
        if (isDemo || transport == null) return
        val hubItemId = itemSummary?.hubId ?: itemId.substringBefore('\u001F')
        val manager = itemSummary?.manager
        val mgrCtx = manager?.let(::RequestManager) ?: EmptyCoroutineContext
        activeScope.launch {
            val result = runCatching {
                withContext(mgrCtx) {
                    if (isMailItem && mailTarget != null) {
                        transport.replyMail(itemId = hubItemId, text = text, clientId = clientId, target = mailTarget)
                    } else {
                        // HttpInboxAssistantTransport.reply strictly requires exactly one of itemId or feedId.
                        transport.reply(itemId = hubItemId, feedId = null, text = text, clientId = clientId)
                    }
                }
            }
            val err = result.exceptionOrNull()
            if (err is CancellationException) throw err
            synchronized(hubStorageLock) {
                if (!isCurrentHubGen(hubGen)) return@launch
                state.update { current ->
                    val prev = current.inboxThreads[itemId] ?: SpatialInboxThreadState()
                    if (result.isSuccess) {
                        val responseJson = result.getOrThrow()
                        val updatedItem = SpatialParityCodecs.parseSingleInboxItem(responseJson, manager)
                        val refreshedTarget = SpatialParityCodecs.parseMailReplyTarget(responseJson)
                            ?: updatedItem?.mailReplyTarget
                            ?: prev.mailReplyTarget
                        val nextMainItems = if (updatedItem != null) {
                            if (current.hubParity.inboxItems.any { it.id == updatedItem.id }) {
                                current.hubParity.inboxItems.map { if (it.id == updatedItem.id) updatedItem else it }
                            } else {
                                current.hubParity.inboxItems
                            }
                        } else {
                            current.hubParity.inboxItems
                        }
                        current.copy(
                            hubParity = current.hubParity.copy(inboxItems = nextMainItems),
                            inboxThreads = current.inboxThreads + (
                                itemId to prev.copy(
                                    replying = false,
                                    replyError = null,
                                    failedReplyText = null,
                                    mailReplyTarget = refreshedTarget,
                                )
                            ),
                        )
                    } else {
                        current.copy(
                            inboxThreads = current.inboxThreads + (
                                itemId to prev.copy(
                                    messages = prev.messages.filterNot { it.id == optimisticMsg.id },
                                    replying = false,
                                    replyError = SpatialErrorFormatting.formatUserFacingError(err!!, current.selectedLanguageTag),
                                    failedReplyText = text,
                                )
                            ),
                        )
                    }
                }
            }
        }
    }

    /** Loads completed Inbox history across active managers on demand via `HttpInboxAssistantTransport.doneHistory`. */
    fun loadInboxDoneHistory(limit: Int = 30) {
        val hubGen: Long
        val transport: InboxAssistantTransport?
        val isDemo: Boolean
        val activeScope: CoroutineScope
        synchronized(hubStorageLock) {
            if (state.value.inboxDoneHistoryLoading) return
            hubGen = currentGenLocked()
            transport = activeInboxTransportLocked()
            isDemo = activeDemoHubLocked() != null && activeLiveConnectionLocked() == null
            activeScope = activeScopeLocked() ?: defaultScope
            if (!isDemo && transport != null) {
                state.update { it.copy(inboxDoneHistoryLoading = true) }
            }
        }
        if (isDemo || transport == null) return
        activeScope.launch {
            val result = runCatching {
                val managers: List<String?> = runCatching { transport.inboxManagers() }
                    .getOrNull()
                    ?.takeIf { it.isNotEmpty() }
                    ?: listOf(null)
                val merged = LinkedHashMap<String, InboxItemSummary>()
                var anySucceeded = false
                var firstError: Throwable? = null
                for (mgr in managers) {
                    val pageResult = runCatching {
                        val root = transport.doneHistory(manager = mgr, before = null, beforeId = null, limit = limit)
                        SpatialParityCodecs.parseInboxItems(root, fallbackManager = mgr).map { it.copy(done = true) }
                    }
                    val pageErr = pageResult.exceptionOrNull()
                    if (pageErr is CancellationException) throw pageErr
                    if (pageResult.isSuccess) {
                        anySucceeded = true
                        pageResult.getOrThrow().forEach { item -> merged.putIfAbsent(item.id, item) }
                    } else if (firstError == null) {
                        firstError = pageErr
                    }
                }
                if (!anySucceeded && firstError != null) throw firstError
                merged.values.toList()
            }
            val err = result.exceptionOrNull()
            if (err is CancellationException) throw err
            synchronized(hubStorageLock) {
                if (!isCurrentHubGen(hubGen)) return@launch
                state.update { current ->
                    if (result.isSuccess) {
                        current.copy(
                            inboxDoneHistory = result.getOrThrow(),
                            inboxDoneHistoryLoading = false,
                        )
                    } else {
                        current.copy(
                            inboxDoneHistoryLoading = false,
                            bannerNotice = SpatialErrorFormatting.formatUserFacingError(err!!, current.selectedLanguageTag),
                        )
                    }
                }
            }
        }
    }

    /** Submits a quick-answer option for a To-do's active `ask` prompt (`answerTaskWithOutcome`), matching `askedAt`. */
    fun answerTodoAsk(todoId: String, askedAt: String, optionLabel: String) {
        if (todoId.isBlank() || optionLabel.isBlank()) return
        val hubGen: Long
        val tasksApi: TasksApi?
        val isDemo: Boolean
        val activeScope: CoroutineScope
        synchronized(hubStorageLock) {
            if (todoId in state.value.mutatingTodoIds) return
            hubGen = currentGenLocked()
            tasksApi = activeTasksApiLocked()
            isDemo = activeDemoHubLocked() != null && activeLiveConnectionLocked() == null
            activeScope = activeScopeLocked() ?: defaultScope
            if (!isDemo && tasksApi != null) {
                state.update { it.copy(mutatingTodoIds = it.mutatingTodoIds + todoId) }
            }
        }
        if (isDemo || tasksApi == null) {
            state.update { current ->
                val updated = current.hubParity.todos.map { t ->
                    if (t.id == todoId && (askedAt.isBlank() || t.ask?.askedAt == askedAt)) t.copy(ask = null, stage = "develop") else t
                }
                current.copy(hubParity = current.hubParity.copy(todos = updated))
            }
            return
        }
        activeScope.launch {
            val result = runCatching {
                tasksApi.answerTaskWithOutcome(
                    todoId = todoId,
                    askedAt = askedAt,
                    answer = persona.core.contracts.api.AskAnswer.Option(optionLabel),
                )
            }
            val err = result.exceptionOrNull()
            if (err is CancellationException) throw err
            synchronized(hubStorageLock) {
                if (!isCurrentHubGen(hubGen)) return@launch
                if (result.isSuccess) {
                    onNoteTodoMutatedLocked(todoId)
                }
                state.update { current ->
                    val nextTodos = if (result.isSuccess) {
                        current.hubParity.todos.map { t ->
                            if (t.id == todoId && t.ask?.askedAt == askedAt) t.copy(ask = null) else t
                        }
                    } else {
                        current.hubParity.todos
                    }
                    current.copy(
                        mutatingTodoIds = current.mutatingTodoIds - todoId,
                        hubParity = current.hubParity.copy(todos = nextTodos),
                        bannerNotice = if (result.isFailure) {
                            SpatialErrorFormatting.formatUserFacingError(err!!, current.selectedLanguageTag)
                        } else {
                            current.bannerNotice
                        },
                    )
                }
            }
        }
    }

    /** Starts or dismisses an open task plan attached to a To-do (`startPlan` / `dismissPlan`), respecting returned plan state. */
    fun resolveTodoPlan(planId: String, todoId: String, start: Boolean) {
        if (planId.isBlank() || todoId.isBlank()) return
        val hubGen: Long
        val tasksApi: TasksApi?
        val isDemo: Boolean
        val activeScope: CoroutineScope
        synchronized(hubStorageLock) {
            if (todoId in state.value.mutatingTodoIds) return
            hubGen = currentGenLocked()
            tasksApi = activeTasksApiLocked()
            isDemo = activeDemoHubLocked() != null && activeLiveConnectionLocked() == null
            activeScope = activeScopeLocked() ?: defaultScope
            if (!isDemo && tasksApi != null) {
                state.update { it.copy(mutatingTodoIds = it.mutatingTodoIds + todoId) }
            }
        }
        if (isDemo || tasksApi == null) {
            state.update { current ->
                val updated = current.hubParity.todos.map { t ->
                    if (t.id == todoId) t.copy(planId = null, stage = if (start) "develop" else t.stage) else t
                }
                current.copy(hubParity = current.hubParity.copy(todos = updated))
            }
            return
        }
        activeScope.launch {
            val result = runCatching {
                val plan = if (start) tasksApi.startPlan(planId, remember = false)
                else tasksApi.dismissPlan(planId)
                tasksApi.noteTodoActionResolved(todoId = todoId, planId = planId, resolvedPlanState = plan.state)
                plan
            }
            val err = result.exceptionOrNull()
            if (err is CancellationException) throw err
            synchronized(hubStorageLock) {
                if (!isCurrentHubGen(hubGen)) return@launch
                if (result.isSuccess) {
                    onNoteTodoMutatedLocked(todoId)
                }
                state.update { current ->
                    val nextTodos = if (result.isSuccess) {
                        val returnedPlan = result.getOrThrow()
                        val planState = returnedPlan.state.trim().lowercase()
                        current.hubParity.todos.map { t ->
                            if (t.id != todoId || t.planId != planId) {
                                t
                            } else if (start) {
                                // Started plan moves out of the "plan" stage; keep historical planId if server kept it.
                                t.copy(stage = if (t.stage == "plan") "develop" else t.stage, planId = if (planState == "started" || planState == "unknown") null else t.planId)
                            } else if (planState == "dismissed" || planState == "unknown") {
                                t.copy(planId = null)
                            } else if (planState == "started") {
                                // Server returned an already-started plan; move out of open-plan stage without claiming dismissal.
                                t.copy(stage = if (t.stage == "plan") "develop" else t.stage)
                            } else {
                                t
                            }
                        }
                    } else {
                        current.hubParity.todos
                    }
                    current.copy(
                        mutatingTodoIds = current.mutatingTodoIds - todoId,
                        hubParity = current.hubParity.copy(todos = nextTodos),
                        bannerNotice = if (result.isFailure) {
                            SpatialErrorFormatting.formatUserFacingError(err!!, current.selectedLanguageTag)
                        } else {
                            current.bannerNotice
                        },
                    )
                }
            }
        }
    }

    /** Accepts a To-do's brief delivery round via `TasksApi.acceptTaskWithDelivery`, matching `askedAt` and refreshing server truth. */
    fun acceptTodoDelivery(todoId: String, askedAt: String) {
        if (todoId.isBlank() || askedAt.isBlank()) return
        val hubGen: Long
        val tasksApi: TasksApi?
        val isDemo: Boolean
        val activeScope: CoroutineScope
        synchronized(hubStorageLock) {
            if (todoId in state.value.mutatingTodoIds) return
            hubGen = currentGenLocked()
            tasksApi = activeTasksApiLocked()
            isDemo = activeDemoHubLocked() != null && activeLiveConnectionLocked() == null
            activeScope = activeScopeLocked() ?: defaultScope
            if (!isDemo && tasksApi != null) {
                state.update { it.copy(mutatingTodoIds = it.mutatingTodoIds + todoId) }
            }
        }
        if (isDemo || tasksApi == null) {
            val now = Instant.now().toString()
            state.update { current ->
                val updated = current.hubParity.todos.map { t ->
                    if (t.id == todoId && t.ask?.askedAt == askedAt) t.copy(ask = null, doneAt = now) else t
                }
                current.copy(hubParity = current.hubParity.copy(todos = updated))
            }
            return
        }
        var shouldRefresh = false
        activeScope.launch {
            val result = runCatching { tasksApi.acceptTaskWithDelivery(todoId, askedAt) }
            val err = result.exceptionOrNull()
            if (err is CancellationException) throw err
            synchronized(hubStorageLock) {
                if (!isCurrentHubGen(hubGen)) return@launch
                shouldRefresh = result.isSuccess
                if (result.isSuccess) {
                    onNoteTodoMutatedLocked(todoId)
                }
                state.update { current ->
                    val nextTodos = if (result.isSuccess) {
                        current.hubParity.todos.map { t ->
                            // Only clear the accepted round's ask; authoritative done_at comes from parity refresh.
                            if (t.id == todoId && t.ask?.askedAt == askedAt) t.copy(ask = null) else t
                        }
                    } else {
                        current.hubParity.todos
                    }
                    current.copy(
                        mutatingTodoIds = current.mutatingTodoIds - todoId,
                        hubParity = current.hubParity.copy(todos = nextTodos),
                        bannerNotice = if (result.isFailure) {
                            SpatialErrorFormatting.formatUserFacingError(err!!, current.selectedLanguageTag)
                        } else {
                            current.bannerNotice
                        },
                    )
                }
            }
            if (shouldRefresh) refreshHubParity()
        }
    }
}
