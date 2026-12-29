package persona.core.data

import java.util.concurrent.atomic.AtomicReference
import kotlinx.coroutines.CompletableDeferred
import kotlinx.coroutines.CoroutineScope
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.SupervisorJob
import kotlinx.coroutines.cancelAndJoin
import kotlinx.coroutines.delay
import kotlinx.coroutines.launch
import kotlinx.coroutines.withTimeout
import persona.core.contracts.ItemsResponse
import persona.core.contracts.SessionKey
import persona.core.contracts.api.ChatSnapshot
import persona.core.contracts.api.DirectionClearResponse

internal class DirectionClearTestEnv(
    val scope: CoroutineScope,
    val connection: FakeConnection,
    val transport: FakeChatTransport,
    val repository: HubChatRepository,
    val snapshot: AtomicReference<ChatSnapshot>,
)

internal class GatedDirectionClearCache(
    private val cached: CachedChat,
    private val onLoadStarted: CompletableDeferred<Unit>? = null,
    private val loadGate: CompletableDeferred<Unit>? = null,
) : ChatItemsCache {
    @Volatile var saved: CachedChat = cached
    override suspend fun load(session: SessionKey): CachedChat {
        onLoadStarted?.complete(Unit)
        loadGate?.await()
        return cached
    }

    override suspend fun save(session: SessionKey, snapshot: CachedChat) {
        saved = snapshot
    }
}

internal suspend fun withObservedDirectionClearRepo(
    key: SessionKey,
    initialResponse: ItemsResponse,
    cache: ChatItemsCache = FakeItemsCache(CachedChat()),
    continuityFactory: (CoroutineScope, String, (ContinuityAdapter.Applied) -> Unit) -> ContinuityAdapter =
        { _, chat, _ -> KotlinContinuityAdapter(chat) },
    block: suspend (DirectionClearTestEnv) -> Unit,
) {
    val job = SupervisorJob()
    val scope = CoroutineScope(job + Dispatchers.Unconfined)
    val connection = FakeConnection()
    val transport = FakeChatTransport().apply { fetch = { initialResponse } }
    val repository = HubChatRepository(
        transport = transport,
        connection = connection,
        cache = cache,
        sessions = FakeSessions(),
        scope = scope,
        continuityFactory = { chat, onApplied -> continuityFactory(scope, chat, onApplied) },
    )
    val snapshot = AtomicReference(ChatSnapshot())
    val observer = scope.launch { repository.observe(key).collect { snapshot.set(it) } }
    try {
        block(DirectionClearTestEnv(scope, connection, transport, repository, snapshot))
    } finally {
        observer.cancelAndJoin()
        job.cancelAndJoin()
    }
}

internal suspend fun awaitCondition(predicate: () -> Boolean) = withTimeout(5_000) {
    while (!predicate()) delay(1)
}

internal fun acceptedDirectionClearReceipt(
    epoch: Long,
    history: String,
    clearFloorSeq: Int,
    clearFloorAt: String? = "2026-12-29T06:00:00Z",
) = DirectionClearResponse(
    operationId = "op-rt-$epoch",
    epoch = epoch,
    phase = DirectionClearResponse.PHASE_ACCEPTED,
    history = history,
    clearFloorSeq = clearFloorSeq,
    clearFloorAt = clearFloorAt,
)

internal class GatedContinuityAdapter(
    chat: String,
    override val asynchronous: Boolean,
    private val onApplied: (ContinuityAdapter.Applied) -> Unit,
    private val frameScope: CoroutineScope,
    private val reloadEntered: AtomicReference<CompletableDeferred<Unit>?> = AtomicReference(null),
    private val reloadGate: AtomicReference<CompletableDeferred<Unit>?> = AtomicReference(null),
    private val restoreEntered: AtomicReference<CompletableDeferred<Unit>?> = AtomicReference(null),
    private val restoreGate: AtomicReference<CompletableDeferred<Unit>?> = AtomicReference(null),
) : ContinuityAdapter {
    private val delegate = KotlinContinuityAdapter(chat)
    override val state get() = delegate.state
    override val behind get() = delegate.behind

    override suspend fun accept(input: ContinuityAdapter.Input, operation: Long?): ContinuityAdapter.Applied? {
        if (input is ContinuityAdapter.Input.Reload) {
            reloadEntered.getAndSet(null)?.complete(Unit)
            reloadGate.getAndSet(null)?.await()
        }
        val applied = delegate.accept(input, operation)
        if (!asynchronous) return applied
        val op = operation?.let { ContinuityAdapter.Operation(it, applied.requests, input.isContent, input.isFillResponse) }
        val frame = applied.copy(
            operations = listOfNotNull(op),
            reloadApplied = input is ContinuityAdapter.Input.Reload || input is ContinuityAdapter.Input.Latest,
            afterApplied = input is ContinuityAdapter.Input.After,
            contentApplied = input.isContent,
            stateChanged = true,
        )
        val gate = if (input is ContinuityAdapter.Input.Restore) restoreGate.getAndSet(null) else null
        if (gate != null) {
            restoreEntered.getAndSet(null)?.complete(Unit)
            frameScope.launch { gate.await(); onApplied(frame) }
        } else {
            onApplied(frame)
        }
        return null
    }
}
