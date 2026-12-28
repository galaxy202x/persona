package persona.core.hub

import java.io.IOException
import java.util.concurrent.atomic.AtomicReference
import kotlinx.coroutines.CancellationException
import kotlinx.coroutines.CoroutineScope
import kotlinx.coroutines.CoroutineStart
import kotlinx.coroutines.async
import kotlinx.coroutines.channels.Channel
import kotlinx.coroutines.coroutineScope
import kotlinx.coroutines.currentCoroutineContext
import kotlinx.coroutines.ensureActive
import kotlinx.coroutines.flow.MutableStateFlow
import kotlinx.coroutines.flow.StateFlow
import kotlinx.coroutines.flow.asStateFlow
import kotlinx.coroutines.flow.collectLatest
import kotlinx.coroutines.flow.combine
import kotlinx.coroutines.flow.distinctUntilChanged
import kotlinx.coroutines.flow.map
import kotlinx.coroutines.launch
import kotlinx.coroutines.sync.Mutex
import kotlinx.coroutines.sync.withLock
import kotlinx.coroutines.withContext
import kotlinx.serialization.SerializationException
import okhttp3.HttpUrl
import okhttp3.MediaType.Companion.toMediaType
import okhttp3.RequestBody.Companion.toRequestBody
import persona.core.contracts.JsonCodec
import persona.core.contracts.SavedPromptsEvent
import persona.core.contracts.UIPlacementAccess
import persona.core.contracts.UIPlacementEdit
import persona.core.contracts.UIPlacementEditResult
import persona.core.contracts.UIPlacementEditor
import persona.core.contracts.UIPlacementEditorState
import persona.core.contracts.UIPlacementEntryPresentationFeature
import persona.core.contracts.UIPlacementPlanFeature
import persona.core.contracts.UIPlacementResolvedFeature
import persona.core.contracts.UIPlacementSnapshot
import persona.core.contracts.UIPlacementTimelineFeature
import persona.core.contracts.UIPlacementTimelineV2Feature
import persona.core.contracts.UIPlacementsChangedEvent
import persona.core.contracts.UIPlacementsFeature
import persona.core.contracts.api.AssistantManagerChoice
import persona.core.contracts.api.HubConnection
import persona.core.contracts.api.RequestManager
import persona.core.contracts.api.SocketHello
import persona.core.contracts.generated.UIPlacementAdoptRecommendation
import persona.core.contracts.generated.UIPlacementApplyPlan
import persona.core.contracts.generated.UIPlacementClearOverride
import persona.core.contracts.generated.UIPlacementLeaf
import persona.core.contracts.generated.UIPlacementManagerID
import persona.core.contracts.generated.UIPlacementOwnerKind
import persona.core.contracts.generated.UIPlacementOwnerRef
import persona.core.contracts.generated.UIPlacementPatch
import persona.core.contracts.generated.UIPlacementPlan
import persona.core.contracts.generated.UIPlacementPlanSource
import persona.core.contracts.generated.UIPlacementPlanSourceKind
import persona.core.contracts.generated.UIPlacementReceipt
import persona.core.contracts.generated.UIPlacementRejectCode
import persona.core.contracts.generated.UIPlacementRejection
import persona.core.contracts.generated.UIPlacementRevision
import persona.core.contracts.generated.UIPlacementScope
import persona.core.contracts.generated.UIPlacementSetEntryVariant
import persona.core.contracts.generated.UIPlacementSetSlot

/** One pairing's public or assistant-private layout. Each reader owns its own state, invalidations and writes. */
class UIPlacementsReader internal constructor(
    scope: CoroutineScope,
    private val connection: HubConnection,
    private val assistant: StateFlow<AssistantManagerChoice.Choice>?,
    private val write: suspend (SocketHello, UIPlacementOwnerRef, UIPlacementPatch) -> UIPlacementReceipt,
    private val plan: suspend (SocketHello, UIPlacementOwnerRef, UIPlacementScope, UIPlacementPlanSource) -> UIPlacementPlan? = { _, _, _, _ -> null },
    private val offered: StateFlow<SocketHello?> = connection.currentHello,
    private val read: suspend (SocketHello, UIPlacementOwnerRef) -> UIPlacementSnapshot?,
) : UIPlacementEditor {
    constructor(
        scope: CoroutineScope,
        connection: OkHttpHubConnection,
        assistant: StateFlow<AssistantManagerChoice.Choice>? = null,
    ) : this(
        scope, connection, assistant,
        { socket, owner, patch -> connection.placementRequest(socket, owner, patch) },
        { socket, owner, targetScope, source -> connection.placementPlanRequest(socket, owner, targetScope, source) },
        connection.offeredHello,
        { socket, owner -> connection.placementRequest<UIPlacementSnapshot>(socket, owner) },
    )

    private data class Source(val socket: SocketHello?, val assistant: AssistantManagerChoice.Choice?)

    private val cache = mutableMapOf<UIPlacementOwnerRef, UIPlacementSnapshot>()
    private val active = MutableStateFlow<Session?>(null)
    private val editor = MutableStateFlow(UIPlacementEditorState())
    override val state = editor.asStateFlow()

    init {
        scope.launch {
            val sources = assistant?.let { combine(offered, it, ::source) } ?: offered.map { source(it, null) }
            // `features_changed` says every feature again: the same placements neither end an edit nor cause a read.
            sources.distinctUntilChanged().collectLatest { source ->
                if (!source.isCurrent()) return@collectLatest
                val (socket, choice) = source
                val publicOwner = socket?.publicOwner()
                val owner = if (choice == null) publicOwner else
                    choice.hubId?.takeIf { it.isNotBlank() && it == socket?.hello?.hubId }
                        ?.let { UIPlacementOwnerRef(UIPlacementOwnerKind.AssistantPrivate, it, UIPlacementManagerID(choice.shown)) }
                // The owner announcement also identifies a Hub with placement routes when its public Manager is offline.
                val privateRoute = choice != null && publicOwner != null
                val access = when {
                    socket == null -> UIPlacementAccess.Unavailable
                    socket.hello.readOnly -> UIPlacementAccess.ReadOnly
                    UIPlacementsFeature !in socket.hello.features && !privateRoute ->
                        if (publicOwner == null) UIPlacementAccess.Unsupported else UIPlacementAccess.Unavailable
                    owner == null -> UIPlacementAccess.Unavailable
                    else -> UIPlacementAccess.Loading
                }
                editor.value = UIPlacementEditorState(owner?.let(cache::get), access, choice)
                if (socket == null || owner == null || access != UIPlacementAccess.Loading) return@collectLatest

                coroutineScope {
                    val session = Session(this, socket, owner, source)
                    active.value = session
                    launch(start = CoroutineStart.UNDISPATCHED) {
                        connection.events.collect { event ->
                            when (event) {
                                is UIPlacementsChangedEvent -> {
                                    val hint = event.invalidation
                                    if (hint.owner == owner && hint.revision.raw.isNotBlank() && hint.scopes.isNotEmpty()) {
                                        session.enqueueRefresh(hint.revision)
                                    }
                                }
                                is SavedPromptsEvent -> if (choice?.owns(event.manager) == true) {
                                    session.enqueueRefresh(null)
                                }
                                else -> Unit
                            }
                        }
                    }
                    try {
                        session.load(null)
                        // Hints that arrive during a request are checked against its canonical reply.
                        for (unit in session.refreshSignals) session.loadNext()
                    } finally {
                        active.value = null
                        session.refreshSignals.cancel()
                    }
                }
            }
        }
    }

    private fun source(socket: SocketHello?, choice: AssistantManagerChoice.Choice?) =
        // A private route is negotiated with its own assistant: the public owner's features say nothing about it.
        Source(if (choice != null && socket?.publicOwner() != null) socket.withFeatures(emptyList()) else socket?.placementsOnly(), choice)

    private fun Source.isCurrent() = this == source(offered.value, this@UIPlacementsReader.assistant?.value)

    override fun refresh() {
        val session = active.value
        if (session != null) {
            session.enqueueRefresh(null)
        } else if (state.value.access == UIPlacementAccess.Unavailable) {
            connection.reconnect()
        }
    }

    override suspend fun edit(preview: UIPlacementSnapshot, change: UIPlacementEdit): UIPlacementEditResult {
        val session = active.value ?: return UIPlacementEditResult.Unavailable
        // An edit survives closing Settings. A socket or assistant change retires its request and response, but once
        // the write returns a receipt (valid -> Saved, invalid -> Failed) that outcome stands.
        val receiptOutcome = AtomicReference<UIPlacementEditResult?>(null)
        val job = session.scope.async {
            session.save(preview, change) { receiptOutcome.set(it) }
        }
        return try {
            job.await()
        } catch (_: CancellationException) {
            currentCoroutineContext().ensureActive()
            receiptOutcome.get() ?: UIPlacementEditResult.Unavailable
        }
    }

    override suspend fun fetchPlan(scope: UIPlacementScope, source: UIPlacementPlanSource): UIPlacementPlan? {
        val session = active.value ?: return null
        return session.fetchPlan(scope, source)
    }

    private sealed interface RefreshKind {
        data object Force : RefreshKind
        data class Revision(val revision: UIPlacementRevision) : RefreshKind
    }

    private inner class Session(
        val scope: CoroutineScope,
        private val socket: SocketHello,
        private val owner: UIPlacementOwnerRef,
        private val source: Source,
    ) {
        val refreshSignals = Channel<Unit>(Channel.CONFLATED)
        private val refreshLock = Any()
        private var pendingRefresh: RefreshKind? = null
        private val requests = Mutex()
        private var authoritative = false
        private val current get() = source.isCurrent()

        fun enqueueRefresh(hint: UIPlacementRevision?) {
            synchronized(refreshLock) {
                pendingRefresh = when {
                    hint == null -> RefreshKind.Force
                    pendingRefresh == null -> RefreshKind.Revision(hint)
                    pendingRefresh is RefreshKind.Revision &&
                        (pendingRefresh as RefreshKind.Revision).revision == hint -> pendingRefresh
                    // Two distinct revisions arrived while busy (potentially out of order), or a forced refresh is
                    // already pending: never downgrade to a single skippable revision hint.
                    else -> RefreshKind.Force
                }
            }
            val _ = refreshSignals.trySend(Unit)
        }

        suspend fun loadNext() {
            val next = synchronized(refreshLock) {
                pendingRefresh.also { pendingRefresh = null }
            } ?: return
            load((next as? RefreshKind.Revision)?.revision)
        }

        suspend fun load(hint: UIPlacementRevision?) = requests.withLock {
            if (!current) return@withLock
            val shown = state.value
            // Only skip a same-revision invalidation when the shown snapshot already came from an authoritative GET.
            // A receipt-only preview after PATCH must still complete its authoritative reread.
            if (shown.access == UIPlacementAccess.Ready && authoritative &&
                hint != null && hint == shown.snapshot?.layout?.revision
            ) return@withLock
            if (shown.access == UIPlacementAccess.Unavailable) editor.value = shown.copy(access = UIPlacementAccess.Loading)
            readLatest()
        }

        suspend fun save(
            preview: UIPlacementSnapshot,
            change: UIPlacementEdit,
            onReceiptOutcome: (UIPlacementEditResult) -> Unit = {},
        ): UIPlacementEditResult = requests.withLock {
            val shown = state.value
            if (!current || shown.access != UIPlacementAccess.Ready) return@withLock UIPlacementEditResult.Unavailable
            if (shown.snapshot !== preview) return@withLock UIPlacementEditResult.Conflict
            val patch = change.patch(preview)
            if (!preview.entryPresentation && patch.requiresEntryPresentation()) return@withLock UIPlacementEditResult.Unavailable
            if (!preview.planSupported && patch.requiresPlan()) return@withLock UIPlacementEditResult.Unavailable
            editor.value = shown.copy(access = UIPlacementAccess.Saving)
            val result = try {
                val receipt = write(socket, owner, patch)
                val validReceipt = receipt.layout.owner == owner && receipt.layout.revision.raw.isNotBlank()
                if (!validReceipt) {
                    onReceiptOutcome(UIPlacementEditResult.Failed)
                    UIPlacementEditResult.Failed
                } else {
                    onReceiptOutcome(UIPlacementEditResult.Saved)
                    // Keep the receipt as an immediate preview while the authoritative GET for the same owner and view
                    // runs, only while this session is still current (never install or cache a retired session's data).
                    // Clear server-computed effective/resolved so the preview recomputes from updated layout + released defaults.
                    if (current) {
                        val acceptedSnapshot = preview.copy(
                            layout = receipt.layout,
                            protectedUndo = receipt.protectedUndo,
                            effective = null,
                            resolved = null,
                        )
                        acceptPreview(acceptedSnapshot)
                    }
                    UIPlacementEditResult.Saved
                }
            } catch (failure: IOException) {
                (failure as? HubFailure).layoutEditResult()
            } catch (_: SerializationException) {
                UIPlacementEditResult.Failed
            }
            if (result == UIPlacementEditResult.Saved) {
                if (current) {
                    // PATCH receipts omit server-resolved layout fields. Always reread the same owner and view once
                    // after a successful write without waiting on WebSocket invalidations. If the connection switches
                    // during reread, the commit already succeeded so the result stays Saved.
                    try {
                        readLatest()
                    } catch (cancelled: CancellationException) {
                        if (current) throw cancelled
                    }
                }
                return@withLock UIPlacementEditResult.Saved
            }
            if (!current) return@withLock if (result == UIPlacementEditResult.Failed) result else UIPlacementEditResult.Unavailable
            when (result) {
                UIPlacementEditResult.Unavailable -> unavailable()
                // The edit may have raced another writer, exceeded the record/body limit, or lost its receipt.
                // Re-read once and leave the choice to the user.
                UIPlacementEditResult.Conflict, UIPlacementEditResult.TooLarge, UIPlacementEditResult.Failed -> readLatest()
                UIPlacementEditResult.Saved -> Unit
            }
            if (!current) return@withLock if (result == UIPlacementEditResult.Failed) result else UIPlacementEditResult.Unavailable
            result
        }

        suspend fun fetchPlan(scope: UIPlacementScope, source: UIPlacementPlanSource): UIPlacementPlan? {
            if (!current || !socket.planSupported(owner)) return null
            val loaded = try {
                plan(socket, owner, scope, source)
            } catch (_: IOException) {
                null
            } catch (_: SerializationException) {
                null
            }
            if (!current || loaded == null) return null
            if (loaded.owner != owner || loaded.scope != scope || loaded.source != source ||
                loaded.revision.raw.isBlank() || loaded.planDigest.isBlank()
            ) return null
            return loaded
        }

        private suspend fun readLatest() {
            val loaded = try {
                read(socket, owner)?.copy(
                    entryPresentation = socket.entryPresentation(owner),
                    planSupported = socket.planSupported(owner),
                    resolvedSupported = socket.resolvedSupported(owner),
                    timelineV2 = socket.timelineV2(owner),
                )
            } catch (failure: IOException) {
                if ((failure as? HubFailure)?.status == 404 && current) {
                    authoritative = false
                    editor.value = UIPlacementEditorState(access = UIPlacementAccess.Unsupported, assistant = source.assistant)
                    return
                }
                null
            } catch (_: SerializationException) {
                null
            }
            if (!accept(loaded) && current) unavailable()
        }

        private fun acceptPreview(preview: UIPlacementSnapshot): Boolean {
            if (!current || preview.layout.owner != owner || preview.layout.revision.raw.isBlank()) return false
            authoritative = false
            if (source.assistant == null) cache[owner] = preview
            editor.value = UIPlacementEditorState(preview, UIPlacementAccess.Saving, source.assistant)
            return true
        }

        private fun accept(loaded: UIPlacementSnapshot?): Boolean {
            if (!current || loaded?.layout?.owner != owner || loaded.layout.revision.raw.isBlank()) return false
            authoritative = true
            if (source.assistant == null) cache[owner] = loaded
            editor.value = UIPlacementEditorState(loaded, UIPlacementAccess.Ready, source.assistant)
            return true
        }

        private fun unavailable() {
            editor.value = state.value.copy(access = UIPlacementAccess.Unavailable)
        }
    }
}

private fun HubFailure?.layoutEditResult(): UIPlacementEditResult {
    val rejection = this?.body?.let { body ->
        runCatching { JsonCodec.decodeFromString<UIPlacementRejection>(body) }.getOrNull()
    }
    val code = rejection?.code
    return when {
        this?.status == 503 -> UIPlacementEditResult.Unavailable
        this?.status == 413 || this?.code == "too_large" -> UIPlacementEditResult.TooLarge
        // reread is the server's explicit instruction to replace the local preview with the newest state. The
        // protected undo and apply_plan report it on every revision/digest mismatch; the save loop then reads once
        // and never replays.
        rejection?.reread == true || this?.status == 409 ||
            code == UIPlacementRejectCode.RevisionConflict ||
            code == UIPlacementRejectCode.RecommendationConflict ||
            code == UIPlacementRejectCode.PlanConflict -> UIPlacementEditResult.Conflict
        else -> UIPlacementEditResult.Failed
    }
}

private val PlacementFeatures = listOf(UIPlacementsFeature, UIPlacementEntryPresentationFeature, UIPlacementPlanFeature,
    UIPlacementResolvedFeature, UIPlacementTimelineFeature, UIPlacementTimelineV2Feature)

private fun SocketHello.withFeatures(features: List<String>) = copy(hello = hello.copy(features = features))

private fun SocketHello.placementsOnly() = withFeatures(PlacementFeatures.filter { it in hello.features })

private fun SocketHello.publicOwner() = hello.uiPlacementsOwner?.takeIf {
    !hello.readOnly && it.kind == UIPlacementOwnerKind.HubPublic &&
        it.hubScope.isNotBlank() && it.hubScope == hello.hubId && it.managerId.raw.isNotBlank()
}

private fun SocketHello.entryPresentation(owner: UIPlacementOwnerRef) =
    owner.kind == UIPlacementOwnerKind.HubPublic && UIPlacementsFeature in hello.features && UIPlacementEntryPresentationFeature in hello.features

private fun SocketHello.planSupported(owner: UIPlacementOwnerRef) =
    owner.kind == UIPlacementOwnerKind.HubPublic && UIPlacementsFeature in hello.features && UIPlacementPlanFeature in hello.features

/** `resolved=android` is only valid on public GET alongside `view=ui_placements_entry_presentation_v1`. */
private fun SocketHello.resolvedSupported(owner: UIPlacementOwnerRef) =
    entryPresentation(owner) && UIPlacementResolvedFeature in hello.features

private fun SocketHello.timelineNegotiated(owner: UIPlacementOwnerRef) =
    owner.kind == UIPlacementOwnerKind.HubPublic && UIPlacementsFeature in hello.features &&
        (UIPlacementTimelineFeature in hello.features || UIPlacementTimelineV2Feature in hello.features)

private fun SocketHello.timelineV2(owner: UIPlacementOwnerRef) =
    owner.kind == UIPlacementOwnerKind.HubPublic && UIPlacementsFeature in hello.features &&
        UIPlacementTimelineV2Feature in hello.features

private fun UIPlacementPatch.requiresPlan() = operations.any { it is UIPlacementApplyPlan }

private fun UIPlacementPatch.requiresEntryPresentation() = operations.any { operation ->
    when (operation) {
        is UIPlacementSetSlot, is UIPlacementSetEntryVariant -> true
        is UIPlacementClearOverride -> operation.leaf.isPresentation()
        is UIPlacementAdoptRecommendation -> operation.confirmed.any { it.leaf.isPresentation() }
        else -> false
    }
}

private fun UIPlacementLeaf.isPresentation() = this == UIPlacementLeaf.Slot || this == UIPlacementLeaf.EntryVariant

private suspend inline fun <reified T> OkHttpHubConnection.placementRequest(
    socket: SocketHello,
    owner: UIPlacementOwnerRef,
    patch: UIPlacementPatch? = null,
): T = withContext(RequestManager("")) {
    val selected = route.value ?: throw HubFailure(HubError.NoNetwork)
    if (currentHello.value?.generation != socket.generation) throw HubFailure(HubError.NoNetwork)
    val body = patch?.let { JsonCodec.encodeToString(UIPlacementPatch.serializer(), it).toRequestBody("application/json".toMediaType()) }
    val path = if (owner.kind == UIPlacementOwnerKind.AssistantPrivate) {
        HttpUrl.Builder().scheme("https").host("example.com").addPathSegments("api/v1/managers")
            .addPathSegment(owner.managerId.raw).addPathSegments("navigation/placements").build().encodedPath
    } else {
        val params = buildList {
            if (socket.entryPresentation(owner)) add("view=$UIPlacementEntryPresentationFeature")
            if (patch == null && socket.resolvedSupported(owner)) add("resolved=android")
            if (socket.timelineNegotiated(owner)) add("timeline=1")
        }
        if (params.isEmpty()) "/api/v1/navigation/placements"
        else "/api/v1/navigation/placements?${params.joinToString("&")}"
    }
    request(
        path,
        method = if (patch == null) "GET" else "PATCH",
        body = body,
        expectedRoute = selected,
    ).use { response ->
        val payload = response.body ?: throw HubFailure(HubError.Protocol)
        JsonCodec.decodeFromString<T>(payload.string())
    }
}

private suspend fun OkHttpHubConnection.placementPlanRequest(
    socket: SocketHello,
    owner: UIPlacementOwnerRef,
    scope: UIPlacementScope,
    source: UIPlacementPlanSource,
): UIPlacementPlan = withContext(RequestManager("")) {
    val selected = route.value ?: throw HubFailure(HubError.NoNetwork)
    if (currentHello.value?.generation != socket.generation) throw HubFailure(HubError.NoNetwork)
    val url = HttpUrl.Builder()
        .scheme("https")
        .host("example.com")
        .addPathSegments("api/v1/navigation/placements/plan")
        .addQueryParameter("scope", scope.raw)
        .addQueryParameter("source", source.kind.raw)
        .apply {
            val presetId = source.presetId
            if (source.kind == UIPlacementPlanSourceKind.Preset && presetId != null) {
                addQueryParameter("preset", presetId.raw)
            }
            if (socket.entryPresentation(owner)) {
                addQueryParameter("view", UIPlacementEntryPresentationFeature)
            }
            if (socket.timelineNegotiated(owner)) {
                addQueryParameter("timeline", "1")
            }
        }
        .build()
    val path = buildString {
        append(url.encodedPath)
        url.encodedQuery?.let { append('?').append(it) }
    }
    request(
        path,
        method = "GET",
        expectedRoute = selected,
    ).use { response ->
        val payload = response.body ?: throw HubFailure(HubError.Protocol)
        JsonCodec.decodeFromString<UIPlacementPlan>(payload.string())
    }
}
