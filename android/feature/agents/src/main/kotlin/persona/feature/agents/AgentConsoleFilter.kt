package persona.feature.agents

import androidx.compose.foundation.layout.fillMaxWidth
import androidx.compose.foundation.layout.padding
import androidx.compose.runtime.Composable
import androidx.compose.runtime.LaunchedEffect
import androidx.compose.runtime.MutableState
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.saveable.rememberSaveable
import androidx.compose.ui.Modifier
import androidx.compose.ui.platform.testTag
import androidx.compose.ui.res.stringResource
import persona.core.contracts.AgentState
import persona.core.contracts.Machine
import persona.core.contracts.Session
import persona.core.designsystem.JEmptyState
import persona.core.designsystem.JSegment
import persona.core.designsystem.JSegmented
import persona.core.designsystem.LocalAgentConsole
import persona.core.designsystem.Tokens
import persona.core.designsystem.icons.PersonaIcons
import persona.core.domain.sort.AgentSource
import persona.core.domain.sort.agentSource

/**
 * Segment inside the native Agent console's Agents tab (#40371, aligned with iOS #17129):
 * Running lists live terminal Agents on online computers grouped by computer;
 * External lists non-terminal / external conversations (e.g. Feishu / Desktop / runtime sources).
 */
enum class AgentConsoleAgentsMode { Running, External }

/** Holds the Running / External segment state and syncs it to [AgentsViewModel] when Agent console mode is active. */
@Composable
internal fun rememberAgentConsoleSegment(model: AgentsViewModel): Pair<Boolean, MutableState<AgentConsoleAgentsMode>> {
    val active = LocalAgentConsole.current
    val segment = rememberSaveable { mutableStateOf(AgentConsoleAgentsMode.Running) }
    LaunchedEffect(model, active, segment.value) {
        model.setConsoleMode(if (active) segment.value else null)
    }
    return active to segment
}

/** Running / External segmented switcher inside Agents when native Agent console mode is enabled. */
@Composable
internal fun AgentConsoleModeBar(mode: AgentConsoleAgentsMode, onSelect: (AgentConsoleAgentsMode) -> Unit) {
    JSegmented(
        options = listOf(
            JSegment(stringResource(R.string.agents_console_running)),
            JSegment(stringResource(R.string.agents_console_external)),
        ),
        selected = if (mode == AgentConsoleAgentsMode.Running) 0 else 1,
        onSelect = { index -> onSelect(if (index == 0) AgentConsoleAgentsMode.Running else AgentConsoleAgentsMode.External) },
        modifier = Modifier
            .fillMaxWidth()
            .padding(bottom = Tokens.Space.s)
            .testTag("agent-console-running-external"),
    )
}

@Composable
internal fun AgentConsoleExternalEmptyState() {
    JEmptyState(
        stringResource(R.string.agents_console_external_empty_title),
        stringResource(R.string.agents_console_external_empty_hint),
        icon = PersonaIcons.agentChat,
    )
}

/**
 * Pure session filter for the native Agent console's Agents view (#40371, aligned with iOS
 * `AgentListProjection.preparedSessions` with `runningTerminalOnly`).
 *
 * - [AgentConsoleAgentsMode.Running]: keeps live terminal Agents (`agentSource == AgentSource.Terminal`)
 *   whose status/state is not offline and whose computer is online.
 * - [AgentConsoleAgentsMode.External]: keeps external conversations (non-terminal sessions such as
 *   Feishu/Lark group sessions or external/desktop runtime sessions) that are not archived.
 */
fun filterAgentConsoleSessions(
    sessions: List<Session>,
    machines: List<Machine>,
    mode: AgentConsoleAgentsMode,
): List<Session> {
    val onlineMachines = machines.asSequence().filter { it.online }.map { it.id }.toSet()
    return when (mode) {
        AgentConsoleAgentsMode.Running -> sessions.filter { session ->
            session.agentSource == AgentSource.Terminal &&
                session.isLive &&
                session.agentState != AgentState.Offline &&
                session.machineId in onlineMachines
        }
        AgentConsoleAgentsMode.External -> sessions.filter { session ->
            !session.archived &&
                !session.assistant &&
                session.agentSource != AgentSource.Terminal
        }
    }
}
