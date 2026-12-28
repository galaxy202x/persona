package persona.spacepro.state

import kotlinx.coroutines.CoroutineScope
import kotlinx.coroutines.channels.BufferOverflow
import kotlinx.coroutines.flow.MutableSharedFlow
import kotlinx.coroutines.flow.SharedFlow
import kotlinx.coroutines.flow.asSharedFlow
import kotlinx.coroutines.launch
import persona.core.contracts.MachinesEvent
import persona.core.contracts.ServerEvent
import persona.core.contracts.SessionsEvent
import persona.core.contracts.api.ChatTransport
import persona.core.contracts.api.HubConnection
import persona.core.demo.DemoHub

/**
 * Keeps the local Space Pro Web shell roster present in the shared native Demo hub event stream.
 */
internal class SpaceProDemoHubConnection(
    private val delegate: DemoHub,
    scope: CoroutineScope,
) : HubConnection by delegate, ChatTransport by delegate {
    private val sharedEvents = MutableSharedFlow<ServerEvent>(
        replay = 0,
        extraBufferCapacity = 64,
        onBufferOverflow = BufferOverflow.DROP_OLDEST,
    )

    override val events: SharedFlow<ServerEvent> = sharedEvents.asSharedFlow()

    init {
        scope.launch {
            delegate.events.collect { event ->
                val mapped = when (event) {
                    is MachinesEvent -> event.copy(
                        machines = SpaceProWebDemoSeed.mergedMachines(event.machines),
                    )

                    is SessionsEvent -> {
                        val existingKeys = event.sessions.mapTo(HashSet()) { it.key }
                        val webSessions = SpaceProWebDemoSeed.sessions.filter {
                            it.machineId == event.machineId && it.key !in existingKeys
                        }
                        event.copy(sessions = event.sessions + webSessions)
                    }

                    else -> event
                }
                sharedEvents.emit(mapped)
            }
        }
    }
}
