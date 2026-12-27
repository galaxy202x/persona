package persona.spacepro

import androidx.compose.ui.semantics.SemanticsConfiguration
import androidx.compose.ui.semantics.SemanticsProperties
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertTrue
import org.junit.Test
import persona.core.contracts.Machine
import persona.core.contracts.Session
import persona.core.contracts.SessionKey
import persona.core.contracts.api.AssistantSearchHit
import persona.core.contracts.api.AssistantSearchResult
import persona.spacepro.state.HubWebDestination
import persona.spacepro.state.SpatialUiState
import persona.spacepro.ui.QuickSwitchEntry
import persona.spacepro.ui.QuickSwitchTarget
import persona.spacepro.ui.SpatialQuickSwitcherModel
import persona.spacepro.ui.quickSwitchResult

class SpaceProQuickSwitchParityTest {
    private val model = SpatialQuickSwitcherModel

    @Test
    fun bothRenderedAndSpokenLabelsUseDisplayNamesButRoutesAndBranchesRemainSearchable() {
        val machine = Machine(id = "opaque-machine", online = true)
        val agent = Session(machine.id, "opaque-agent", title = "Claude Code", cwd = "/work/hidden", branch = "fix/layout")
        val chat = Session(machine.id, "opaque-chat", assistant = true)
        val entries = model.buildEntries(
            SpatialUiState(sessions = listOf(agent, chat), machines = listOf(machine)),
            untitledSession = "New session",
            untitledChat = "New chat",
            unnamedComputer = "My computer",
            workbenchDetail = { "Review tasks" },
        )
        val session = entries.single { it.target is QuickSwitchTarget.AgentSession }
        assertEquals("New session", session.title)
        assertEquals("My computer", session.subtitle)
        assertEquals("New chat", entries.single { it.target is QuickSwitchTarget.AssistantChat }.title)
        assertEquals("My computer", entries.single { it.target is QuickSwitchTarget.RemoteScreen }.title)
        assertEquals(session.id, model.filterEntries(entries, "fix/layout").single().id)
        val page = model.filterEntries(entries, HubWebDestination.Extensions.routePath).single()
        assertEquals(QuickSwitchTarget.Workbench(HubWebDestination.Extensions), page.target)
        assertEquals("Review tasks", page.subtitle)
        for (entry in entries) {
            val label = SemanticsConfiguration().apply { quickSwitchResult(entry, "Result", false) }
            val words = label[SemanticsProperties.ContentDescription].single()
            assertFalse(words.contains("opaque"))
            assertFalse(words.contains("hidden"))
            assertFalse(words.contains('/'))
            assertFalse(words.contains("Claude Code"))
        }
    }

    @Test
    fun aFullLocalListIncludesHistoryAndPreservesTheSelectedTargetAndBothRankings() {
        val local = List(model.MAX_VISIBLE_ENTRIES) { index ->
            val machine = Machine(id = "local-$index", name = "Computer $index")
            QuickSwitchEntry(machine.id, machine.name, "", QuickSwitchTarget.RemoteScreen(machine))
        }
        val history = List(20) { AssistantSearchResult("chat-$it", "desk", "Conversation $it") }
        for (selected in local) {
            val visible = model.mergeRemoteChatHits(local, history, highlightedId = selected.id)
            assertEquals(model.MAX_VISIBLE_ENTRIES, visible.size)
            assertEquals(local.take(2), visible.take(2))
            assertTrue(visible[2].target is QuickSwitchTarget.RemoteChatHit)
            assertEquals(selected, visible[model.highlightIndex(visible, selected.id)])
            val localEntries = visible.filter { it.target is QuickSwitchTarget.RemoteScreen }
            assertEquals(local.filter { it in localEntries }, localEntries)
            val remote = visible.mapNotNull { (it.target as? QuickSwitchTarget.RemoteChatHit)?.sessionKey?.sessionId }
            assertEquals(history.take(remote.size).map { it.sessionId }, remote)
        }
        assertEquals(0, model.highlightIndex(emptyList(), "gone"))
        assertEquals(0, model.highlightIndex(local, "gone"))
        assertEquals(local.first(), model.mergeRemoteChatHits(local, history, limit = 1).single())
        assertEquals(model.MAX_VISIBLE_ENTRIES, model.mergeRemoteChatHits(emptyList(), history).size)
        assertTrue(model.mergeRemoteChatHits(local, history, limit = 0).isEmpty())
    }

    @Test
    fun anUnnamedArchivedConversationHasAReadableLabelWithoutChangingTheNavigationKey() {
        val hit = AssistantSearchResult(
            sessionId = "opaque-thread",
            machineId = "desk",
            title = "",
            archived = true,
            hits = listOf(AssistantSearchHit(snippet = "Our plans for spring")),
        )
        val result = model.mergeRemoteChatHits(emptyList(), listOf(hit, hit), untitledChat = "New chat").single()
        assertEquals("New chat", result.title)
        assertEquals("Our plans for spring", result.subtitle)
        val target = result.target as QuickSwitchTarget.RemoteChatHit
        assertEquals(SessionKey("desk", "opaque-thread"), target.sessionKey)
        assertEquals("", target.title)
        assertEquals(
            "New chat",
            model.mergeRemoteChatHits(emptyList(), listOf(hit.copy(title = hit.sessionId)), untitledChat = "New chat").single().title,
        )
    }
}
