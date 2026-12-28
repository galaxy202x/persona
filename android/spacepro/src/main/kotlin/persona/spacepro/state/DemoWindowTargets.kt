package persona.spacepro.state

import persona.core.contracts.AgentState
import persona.core.contracts.Machine
import persona.core.contracts.Session
import persona.core.contracts.SessionKey

/**
 * Resolves external Web-shell seed ids to the native offline Demo roster.
 *
 * Non-Demo modes are intentionally strict: an unknown machine or session is never silently bound to another
 * resource. Demo mode accepts aliases and safe fallbacks for local seed ids and blank launch extras.
 */
object DemoWindowTargets {
    private val webMachineAliases = mapOf(
        "macbook-16" to "macbook",
        "studio-dev" to "studio",
        "office-mini" to "mini",
    )

    private val webMachineAliasCandidates = mapOf(
        "studio-dev" to listOf("studio-m2", "studio"),
    )

    // The Web shell roster uses the host ID `studio-m2`; `studio-dev` is its hostname/request alias.
    private val webSessionMachineAliases = mapOf(
        "studio-dev" to "studio-m2",
    )

    fun resolveAgentSession(
        state: SpatialUiState,
        requestedMachineId: String?,
        requestedSessionId: String?,
    ): SessionKey? {
        val machineId = requestedMachineId?.trim()?.takeIf(String::isNotEmpty)
        val sessionId = requestedSessionId?.trim()?.takeIf(String::isNotEmpty)
        val requestedKey = if (machineId != null && sessionId != null) SessionKey(machineId, sessionId) else null
        val exactSession = requestedKey?.let { key ->
            state.sessionByKey[key]?.takeIf { isOpenAgentSession(it, state) }
        }
        if (exactSession != null) return exactSession.key

        val demoAliasedSession = if (state.workspaceMode == WorkspaceMode.Demo) {
            requestedKey?.let { key ->
                val aliasedMachineId = webSessionMachineAliases[key.machineId] ?: key.machineId
                state.sessionByKey[SessionKey(aliasedMachineId, key.sessionId)]
                    ?.takeIf { isOpenAgentSession(it, state) }
            }
        } else {
            null
        }
        if (demoAliasedSession != null) return demoAliasedSession.key

        val demo = state.workspaceMode == WorkspaceMode.Demo
        if (!demo) return requestedKey

        val candidates = state.agentSessions
            .filter { it.key !in state.agentLifecycle.pendingRemovals }
        if (candidates.isEmpty()) return null

        val requestedAgent = inferAgentKind(sessionId)
        val aliasedMachineId = machineId?.let(webMachineAliases::get)
        val sameMachine = aliasedMachineId ?: machineId
        val activeStates = setOf(AgentState.NeedsYou, AgentState.Working, AgentState.Unread)

        val selected = candidates
            .firstOrNull { session ->
                sameMachine != null && session.machineId == sameMachine &&
                    requestedAgent != null && session.agent.equals(requestedAgent, ignoreCase = true) &&
                    session.foldedState in activeStates
            }
            ?: candidates.firstOrNull { session ->
                requestedAgent != null && session.agent.equals(requestedAgent, ignoreCase = true) &&
                    session.foldedState in activeStates
            }
            ?: candidates.firstOrNull { session ->
                sameMachine != null && session.machineId == sameMachine &&
                    session.foldedState in activeStates
            }
            ?: candidates.firstOrNull { it.foldedState == AgentState.NeedsYou }
            ?: candidates.firstOrNull { it.foldedState in activeStates }
            ?: candidates.firstOrNull()
        return selected?.key
    }

    fun resolveRemoteMachine(
        state: SpatialUiState,
        requestedMachineId: String?,
    ): Machine? {
        val requestedId = requestedMachineId?.trim()?.takeIf(String::isNotEmpty)
        val demo = state.workspaceMode == WorkspaceMode.Demo
        if (requestedId == null) {
            if (!demo) return null
            return state.firstOnlineScreenSharingMachine
                ?: state.firstOnlineMachine
                ?: state.deduplicatedMachines.firstOrNull { it.online }
                ?: state.deduplicatedMachines.firstOrNull()
        }

        val strictFallback = RemoteScreenTargets.machineForRequest(state, requestedId)
        if (!demo) return strictFallback

        val exact = state.machineById[requestedId]?.takeIf { !it.pending }
        if (exact != null) return exact

        val aliasMachine = webMachineAliasCandidates[requestedId]
            ?.firstNotNullOfOrNull { id -> state.machineById[id] }
            ?: webMachineAliases[requestedId]?.let { id -> state.machineById[id] }
        if (aliasMachine != null) return aliasMachine
        return state.firstOnlineScreenSharingMachine
            ?: state.firstOnlineMachine
            ?: state.deduplicatedMachines.firstOrNull { it.online }
            ?: state.deduplicatedMachines.firstOrNull()
    }

    private fun isOpenAgentSession(session: Session, state: SpatialUiState): Boolean =
        !session.assistant &&
            !session.archived &&
            session.sourceKind != SpatialSessionStreamCoordinator.READ_ONLY_ARCHIVED_STUB_SOURCE_KIND &&
            session.key !in state.agentLifecycle.pendingRemovals

    private fun inferAgentKind(sessionId: String?): String? {
        val id = sessionId?.lowercase().orEmpty()
        return when {
            id.contains("claude") -> "claude"
            id.contains("codex") -> "codex"
            else -> null
        }
    }
}
