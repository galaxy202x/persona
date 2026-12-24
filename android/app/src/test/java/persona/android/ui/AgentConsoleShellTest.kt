package persona.android.ui

import org.junit.Assert.assertEquals
import org.junit.Test
import persona.core.navigation.AppTab
import persona.feature.settings.AGENT_CONSOLE_SETTINGS_TAB_KEY

class AgentConsoleShellTest {
    @Test
    fun agentConsoleTabItemsHaveThreeNativeTabsWithBadges() {
        val items = agentConsoleTabItems(
            mainChatLabel = "Main chat",
            agentsLabel = "Agents",
            settingsLabel = "Settings",
            badges = mapOf(AppTab.Persona to 2, AppTab.Agents to 5),
        )
        assertEquals(3, items.size)
        assertEquals(listOf(AppTab.Persona.name, AppTab.Agents.name, AGENT_CONSOLE_SETTINGS_TAB_KEY), items.map { it.key })
        assertEquals(listOf("Main chat", "Agents", "Settings"), items.map { it.label })
        assertEquals(listOf(2, 5, 0), items.map { it.badge })
    }
}
