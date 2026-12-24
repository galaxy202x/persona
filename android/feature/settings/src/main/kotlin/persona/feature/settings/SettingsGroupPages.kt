package persona.feature.settings

import androidx.compose.runtime.Composable
import androidx.compose.runtime.collectAsState
import androidx.compose.runtime.getValue
import androidx.compose.ui.res.stringResource
import androidx.navigation3.runtime.NavKey
import persona.core.designsystem.*
import persona.core.designsystem.icons.PersonaIcons
import persona.core.designsystem.icons.PhIcon
import persona.core.navigation.SettingsPage
import persona.core.navigation.SettingsPageRoute

private data class GroupPageRow(
    val page: SettingsPage,
    val title: Int,
    val icon: PhIcon,
    val subtitle: Int? = null,
    val value: String? = null,
)

/** Settings › General: device basics aligned with Web General (language, sidebar, translation, and about/updates). */
@Composable
internal fun GeneralSettingsPage(
    services: SettingsServices,
    translationValue: String?,
    updateValue: String?,
    selected: NavKey?,
    onOpen: (SettingsPage) -> Unit,
    onBack: () -> Unit,
    footer: @Composable () -> Unit = {},
) {
    val rows = listOfNotNull(
        GroupPageRow(SettingsPage.Language, R.string.settings_language_title, PersonaIcons.servedPage),
        services.sidebarNavigation?.let {
            GroupPageRow(
                SettingsPage.SidebarPages,
                R.string.settings_sidebar_pages_title,
                PersonaIcons.sidebar,
                R.string.settings_sidebar_pages_detail,
            )
        },
        GroupPageRow(
            SettingsPage.Translation,
            R.string.settings_translation_title,
            PersonaIcons.translate,
            R.string.settings_row_translation_subtitle,
            translationValue,
        ),
        GroupPageRow(
            SettingsPage.About,
            R.string.settings_home_about,
            PersonaIcons.info,
            R.string.settings_home_about_detail,
            updateValue,
        ),
    )
    JListPage(title = stringResource(R.string.settings_home_general), onBack = onBack) {
        rows.forEachIndexed { index, row ->
            item(row.page.name) {
                JGroupItem(GroupPosition.of(index, rows.size)) {
                    JRow(
                        title = stringResource(row.title),
                        leadingIcon = row.icon,
                        subtitle = row.subtitle?.let { stringResource(it) },
                        value = row.value,
                        selected = selected == SettingsPageRoute(row.page),
                        onClick = { onOpen(row.page) },
                    )
                }
            }
        }
        item("general-footer") { footer() }
    }
}

/**
 * Settings › Advanced: hub management consolidated off Settings home (aligned with Web ADVANCED_HUB_TABS:
 * Assistants and Devices). Experimental device toggles live in Settings › Labs.
 */
@Composable
internal fun AdvancedSettingsPage(
    services: SettingsServices,
    selected: NavKey?,
    onOpen: (SettingsPage) -> Unit,
    onBack: () -> Unit,
    footer: @Composable () -> Unit = {},
) {
    val shortSettings = LocalNativeTemplateStore.current?.state?.collectAsState()?.value?.shortSettings == true
    val hubRows = listOfNotNull(
        services.managers?.takeUnless { services.demo }?.let {
            GroupPageRow(SettingsPage.Managers, R.string.settings_managers_title, PersonaIcons.person, R.string.settings_managers_hint)
        },
        GroupPageRow(SettingsPage.Devices, R.string.settings_devices_title, PersonaIcons.thisDevice, R.string.settings_row_devices_subtitle),
    )
    val extraRows = if (!shortSettings) emptyList() else listOfNotNull(
        GroupPageRow(SettingsPage.Persona, R.string.settings_avatar_title, PersonaIcons.persona),
        GroupPageRow(SettingsPage.NotificationBackground, R.string.settings_notification_background_title, PersonaIcons.notifications, R.string.settings_home_notifications_detail),
        GroupPageRow(SettingsPage.DigitalAssistant, R.string.settings_digital_assistant_title, PersonaIcons.ai, R.string.settings_digital_assistant_detail),
        GroupPageRow(SettingsPage.ModelConfig, R.string.settings_home_models, PersonaIcons.memory, R.string.settings_home_models_detail),
        GroupPageRow(SettingsPage.Triage, R.string.settings_home_automation, PersonaIcons.schedule, R.string.settings_home_automation_detail),
        GroupPageRow(SettingsPage.StandingAuthorizations, R.string.settings_standing_title, PersonaIcons.privacy, R.string.settings_home_permissions_detail),
        GroupPageRow(SettingsPage.Integrations, R.string.settings_home_integrations, PersonaIcons.plugins, R.string.settings_home_integrations_detail),
        services.hubs?.let { GroupPageRow(SettingsPage.Hubs, R.string.settings_row_hubs, PersonaIcons.server, R.string.settings_row_hubs_subtitle) },
        services.hubUpdates?.takeUnless { services.demo }?.let {
            GroupPageRow(SettingsPage.HubUpdate, R.string.settings_row_hub_update, PersonaIcons.retry, R.string.settings_row_hub_update_subtitle)
        },
        services.sharingSite?.takeUnless { services.demo }?.let {
            GroupPageRow(SettingsPage.SharingLinks, R.string.settings_sharing_links_title, PersonaIcons.link, R.string.settings_sharing_links_subtitle)
        },
        GroupPageRow(SettingsPage.Storage, R.string.settings_storage_title, PersonaIcons.archive),
        GroupPageRow(SettingsPage.Labs, R.string.settings_home_labs, PersonaIcons.ai, R.string.settings_home_labs_detail),
    )
    JListPage(title = stringResource(if (shortSettings) R.string.settings_templates_more_settings else R.string.settings_home_advanced), onBack = onBack) {
        if (extraRows.isNotEmpty()) {
            item("advanced-more-head") { JSectionHeader(stringResource(R.string.settings_templates_more_settings)) }
            extraRows.forEachIndexed { index, row ->
                item("more-${row.page.name}") {
                    JGroupItem(GroupPosition.of(index, extraRows.size)) {
                        JRow(
                            title = stringResource(row.title),
                            leadingIcon = row.icon,
                            subtitle = row.subtitle?.let { stringResource(it) },
                            selected = selected == SettingsPageRoute(row.page),
                            onClick = { onOpen(row.page) },
                        )
                    }
                }
            }
        }
        item("advanced-hub-head") { JSectionHeader(stringResource(R.string.settings_group_hub)) }
        hubRows.forEachIndexed { index, row ->
            item(row.page.name) {
                JGroupItem(GroupPosition.of(index, hubRows.size)) {
                    JRow(
                        title = stringResource(row.title),
                        leadingIcon = row.icon,
                        subtitle = row.subtitle?.let { stringResource(it) },
                        selected = selected == SettingsPageRoute(row.page),
                        onClick = { onOpen(row.page) },
                    )
                }
            }
        }
        item("advanced-footer") { footer() }
    }
}
