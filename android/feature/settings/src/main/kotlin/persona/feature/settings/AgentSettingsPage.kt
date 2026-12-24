package persona.feature.settings

import androidx.compose.foundation.lazy.itemsIndexed
import androidx.compose.runtime.Composable
import androidx.compose.runtime.collectAsState
import androidx.compose.runtime.getValue
import androidx.compose.runtime.remember
import androidx.compose.ui.res.stringResource
import kotlinx.coroutines.flow.flowOf
import persona.core.designsystem.GroupPosition
import persona.core.designsystem.JGroupItem
import persona.core.designsystem.JListPage
import persona.core.designsystem.JRow
import persona.core.designsystem.LocalAppStyleStore
import persona.core.navigation.SettingsPage

/** Settings › Agents page body, kept out of [SettingsPageContent] to stay under the Compose budget. */
@Composable
internal fun AgentSettingsPage(
    services: SettingsServices,
    onOpen: (SettingsPage) -> Unit,
    onBack: () -> Unit,
) {
    val styleStore = LocalAppStyleStore.current
    val homeTerminalAvailable by (services.homeTerminalAvailable
        ?: remember { flowOf(true) }).collectAsState(initial = services.homeTerminalAvailable == null)
    JListPage(title = stringResource(R.string.settings_home_agents), onBack = onBack) {
        val entries = listOf(
            SettingsPage.ClaudeCode to R.string.settings_row_claude,
            SettingsPage.Codex to R.string.settings_row_codex,
            SettingsPage.Agy to R.string.settings_row_agy,
            SettingsPage.Triage to R.string.settings_triage_title,
        )
        itemsIndexed(entries) { index, (destination, title) ->
            JGroupItem(GroupPosition.of(index, entries.size)) {
                JRow(stringResource(title), onClick = { onOpen(destination) })
            }
        }
        val displaySettings = services.agentsDisplay.takeUnless { services.demo }
        if (displaySettings != null) item("herdr-tab-name") {
            AgentHerdrTabNameSetting(displaySettings)
        }
        if (displaySettings != null) item("hide-agent-introduced-unread") {
            AgentQuietIntroducedUnreadSetting(displaySettings)
        }
        if (styleStore != null && !services.demo && homeTerminalAvailable) item("put-in-terminal") {
            PutInTerminalSetting(styleStore)
        }
        item("templates") {
            AgentTemplatesEntry { onOpen(SettingsPage.Templates) }
        }
        services.readSettings?.takeUnless { services.demo }?.let { preferences ->
            item("manual-read") { ManualReadSection(preferences) }
        }
    }
}
