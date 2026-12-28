package persona.feature.agents

import org.junit.Assert.*
import org.junit.Test
import persona.core.contracts.Session
import persona.core.contracts.api.*
import persona.core.domain.sort.AgentListSettings

class HighlightRowsTest {
    @Test fun staleSummariesCannotBypassManagerOrVisibilityAndLiveRowsWin() {
        fun sample(id: String) = Session("desk", id, title = "Report")
        val live = sample("active").copy(title = "Updated report")
        val stale = sample("hidden")
        val rows = listOf(
            sample("active"), sample("waiting"), sample("other").copy(manager = "other"),
            sample("child").copy(isSubagent = true), stale, sample("paged"), sample("archived").copy(archived = true),
        )
        val group = HighlightSection(HighlightTier.Focused, false, rows.map { HighlightRow(it.key, it, HighlightReason.Message) })
        val page = AgentsPageState(settings = AgentListSettings(query = "report"))
        val result = highlightRows(listOf(group), page, mapOf(live.key to live), setOf(live.key, stale.key),
            setOf(sample("waiting").key), CurrentAssistant(), null, AgentOperationsSnapshot())
        assertEquals(listOf(live, sample("paged")), result.single().rows.map { it.summary })
        assertTrue(highlightRows(listOf(group), page, emptyMap(), emptySet(), emptySet(),
            CurrentAssistant(), GroupFilter("g01234567"), AgentOperationsSnapshot()).isEmpty())
    }

    @Test fun waitingStaysOpenAndSearchRevealsFoldedAndCappedResults() {
        val groups = listOf(HighlightTier.NeedsYou, HighlightTier.Focused, HighlightTier.Recent).map { tier ->
            HighlightSection(tier, tier != HighlightTier.Focused, (1..11).map {
                val s = Session("desk", "${tier.wire}-$it", title = "Report")
                HighlightRow(s.key, s, HighlightReason.Message)
            })
        }
        val state = HighlightsView(true) {}
        val page = AgentsPageState()
        val tree = state.tree(groups, page)
        assertEquals(21, tree.filterIsInstance<TreeRowEntry>().size)
        assertEquals(1, tree.filterIsInstance<TreeShowAllEntry>().size)
        state.expanded = true
        assertEquals(22, state.tree(groups, page).filterIsInstance<TreeRowEntry>().size)
        val searching = page.copy(settings = AgentListSettings(query = "report"))
        assertEquals(33, state.tree(groups, searching).filterIsInstance<TreeRowEntry>().size)
    }
}
