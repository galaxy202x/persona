@file:OptIn(androidx.compose.material3.adaptive.ExperimentalMaterial3AdaptiveApi::class)

package persona.android.ui

import androidx.activity.compose.BackHandler
import androidx.compose.foundation.background
import androidx.compose.foundation.layout.Box
import androidx.compose.foundation.layout.fillMaxSize
import androidx.compose.material3.adaptive.ExperimentalMaterial3AdaptiveApi
import androidx.compose.material3.adaptive.layout.PaneScaffoldDirective
import androidx.compose.runtime.Composable
import androidx.compose.runtime.CompositionLocalProvider
import androidx.compose.runtime.LaunchedEffect
import androidx.compose.runtime.MutableState
import androidx.compose.runtime.State
import androidx.compose.runtime.getValue
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.remember
import androidx.compose.runtime.rememberUpdatedState
import androidx.compose.runtime.saveable.rememberSaveable
import androidx.compose.runtime.setValue
import androidx.compose.ui.Modifier
import androidx.compose.ui.res.stringResource
import androidx.lifecycle.compose.collectAsStateWithLifecycle
import androidx.navigation3.runtime.NavBackStack
import androidx.navigation3.runtime.NavEntry
import androidx.navigation3.runtime.NavKey
import androidx.navigation3.runtime.entryProvider
import persona.android.R
import persona.android.navigation.SettingsSheetNavigator
import persona.core.designsystem.HomeChrome
import persona.core.designsystem.LocalAgentConsole
import persona.core.designsystem.LocalAssistantWaiting
import persona.core.designsystem.LocalHomeChrome
import persona.core.designsystem.LocalNativeTemplateStore
import persona.core.designsystem.NavItem
import persona.core.designsystem.PersonaTheme
import persona.core.designsystem.icons.PersonaIcons
import persona.core.navigation.AppTab
import persona.core.navigation.ExtensionUiRoute
import persona.core.navigation.Navigator
import persona.core.navigation.PairingRoute
import persona.core.navigation.SettingsPage
import persona.core.navigation.SettingsPageRoute
import persona.core.navigation.SettingsRoute
import persona.feature.assistant.assistantEntries
import persona.feature.settings.AGENT_CONSOLE_SETTINGS_TAB_KEY
import persona.feature.settings.ExtensionConversationPage
import persona.feature.settings.SettingsScreen
import persona.feature.settings.SettingsServices
import persona.feature.settings.SidebarOrganizerPage
import persona.feature.settings.buildAgentConsoleTabItems
import persona.feature.settings.settingsDetailEntries
import persona.feature.settings.toInitialPage
import persona.platform.phonetools.PhoneToolsRoute
import persona.platform.phonetools.PhoneToolsScreen

/**
 * Opt-in native Agent console tab model (#40371, aligned with iOS `AgentConsoleRoot` #17129).
 * Active only when `NativeTemplateStore.enabled == true`; default Persona UI never renders this.
 */
internal class AgentConsoleShellState(
    val active: State<Boolean>,
    val settingsTabOpen: MutableState<Boolean>,
) {
    val enabled: Boolean get() = active.value
}

@Composable
internal fun rememberAgentConsoleShellState(): AgentConsoleShellState {
    val store = LocalNativeTemplateStore.current
    val enabled = store?.state?.collectAsStateWithLifecycle()?.value?.enabled == true
    val active = rememberUpdatedState(enabled)
    val settingsTabOpen = rememberSaveable { mutableStateOf(false) }
    return remember(active, settingsTabOpen) { AgentConsoleShellState(active, settingsTabOpen) }
}

@Composable
internal fun AgentConsoleModeEffects(
    enabled: Boolean,
    onModeChanged: () -> Unit,
) {
    var seen by remember { mutableStateOf(enabled) }
    LaunchedEffect(enabled) {
        if (seen == enabled) return@LaunchedEffect
        seen = enabled
        onModeChanged()
    }
}

internal fun agentConsoleTabItems(
    mainChatLabel: String,
    agentsLabel: String,
    settingsLabel: String,
    badges: Map<AppTab, Int>,
): List<NavItem> = buildAgentConsoleTabItems(
    mainChatKey = AppTab.Persona.name,
    mainChatLabel = mainChatLabel,
    mainChatBadge = badges[AppTab.Persona] ?: 0,
    agentsKey = AppTab.Agents.name,
    agentsLabel = agentsLabel,
    agentsBadge = badges[AppTab.Agents] ?: 0,
    settingsLabel = settingsLabel,
)

@Composable
internal fun agentConsoleHomeChrome(
    badges: Map<AppTab, Int>,
    selectedKey: String,
    onSelectKey: (String) -> Unit,
    barHeight: androidx.compose.runtime.MutableIntState? = null,
    leading: @Composable () -> Unit = {},
): HomeChrome = HomeChrome(
    items = agentConsoleTabItems(
        mainChatLabel = stringResource(R.string.app_main_chat),
        agentsLabel = stringResource(R.string.app_tab_agents),
        settingsLabel = stringResource(R.string.app_tab_settings),
        badges = badges,
    ),
    selected = selectedKey,
    onSelect = onSelectKey,
    leading = leading,
    barHeight = barHeight,
    showSwitch = true,
)

@Composable
internal fun resolveShellHomeChrome(
    primary: Boolean,
    consoleActive: Boolean,
    items: List<NavItem>,
    badges: Map<AppTab, Int>,
    selected: AppTab,
    mergedHere: Boolean,
    barHeight: androidx.compose.runtime.MutableIntState,
    leading: @Composable () -> Unit,
    onSelectTab: (AppTab) -> Unit,
    onOpenSettingsTab: () -> Unit,
): HomeChrome? = when {
    !primary -> null
    consoleActive -> agentConsoleHomeChrome(
        badges = badges,
        selectedKey = selected.name,
        onSelectKey = { key ->
            if (key == AGENT_CONSOLE_SETTINGS_TAB_KEY) onOpenSettingsTab()
            else onSelectTab(AppTab.valueOf(key))
        },
        barHeight = barHeight,
        leading = leading,
    )
    else -> HomeChrome(
        items = items,
        selected = selected.name,
        onSelect = { onSelectTab(AppTab.valueOf(it)) },
        barHeight = barHeight,
        leading = leading,
        showSwitch = !mergedHere,
    )
}

@Composable
internal fun ShellSettingsOverlay(
    consoleTab: Boolean,
    session: ShellSession,
    services: SettingsServices,
    organizerPages: List<SidebarOrganizerPage>,
    shell: ShellHost,
    navigator: Navigator,
    settingsSheetStack: NavBackStack<NavKey>,
    badges: Map<AppTab, Int>,
    waiting: Map<String, Int>,
    regular: Boolean,
    directive: PaneScaffoldDirective,
    hinges: List<androidx.compose.material3.adaptive.HingeInfo>,
    askSubscriptions: (Navigator, String) -> Unit,
    composeExtensions: (Navigator, String, String?) -> Unit,
    conversationPage: @Composable (Navigator, ExtensionUiRoute) -> ExtensionConversationPage?,
    pageModules: List<persona.core.moduleapi.PersonaModule>,
    appContext: android.content.Context,
    uriHandler: androidx.compose.ui.platform.UriHandler,
    onDismissSheet: () -> Unit,
    onCloseConsoleToTab: (AppTab) -> Unit,
    fallback: (NavKey, Navigator) -> NavEntry<NavKey>,
    paneMeta: (NavKey) -> Map<String, Any>,
) {
    val closeAction: () -> Unit = if (consoleTab) ({ onCloseConsoleToTab(AppTab.Persona) }) else onDismissSheet
    val settingsNavigator = remember(navigator, settingsSheetStack, consoleTab) {
        SettingsSheetNavigator(settingsSheetStack, close = closeAction, outside = navigator)
    }
    if (consoleTab) {
        BackHandler(settingsSheetStack.size <= 1) { onCloseConsoleToTab(AppTab.Persona) }
    }
    val scopedServices = services.withSidebarOrganizerPages(organizerPages)
    val paneDirective = if (regular) directive else directive.onePane()
    val body: @Composable () -> Unit = {
        CompositionLocalProvider(LocalAssistantWaiting provides waiting) {
            val settingsEntries = entryProvider<NavKey>(fallback = { key -> fallback(key, settingsNavigator) }) {
                entry<SettingsRoute> {
                    if (consoleTab) {
                        CompositionLocalProvider(
                            LocalAgentConsole provides true,
                            LocalHomeChrome provides agentConsoleHomeChrome(
                                badges = badges,
                                selectedKey = AGENT_CONSOLE_SETTINGS_TAB_KEY,
                                onSelectKey = { key ->
                                    when (key) {
                                        AppTab.Persona.name -> onCloseConsoleToTab(AppTab.Persona)
                                        AppTab.Agents.name -> onCloseConsoleToTab(AppTab.Agents)
                                    }
                                },
                            ),
                        ) {
                            SettingsScreen(
                                scopedServices,
                                initialPage = "settings",
                                onPhoneData = { settingsNavigator.navigate(PhoneToolsRoute) },
                                onExitDemo = shell::exitDemo,
                                onOpen = { settingsNavigator.navigate(SettingsPageRoute(it)) },
                                onBack = null,
                                onNavigate = settingsNavigator::navigate,
                                onClose = null,
                            )
                        }
                    } else {
                        SettingsScreen(
                            scopedServices,
                            initialPage = "settings",
                            onPhoneData = { settingsNavigator.navigate(PhoneToolsRoute) },
                            onExitDemo = shell::exitDemo,
                            onOpen = { settingsNavigator.navigate(SettingsPageRoute(it)) },
                            onBack = null,
                            onNavigate = settingsNavigator::navigate,
                            onClose = onDismissSheet,
                        )
                    }
                }
                entry<SettingsPageRoute> { route ->
                    if (route.page == SettingsPage.PhoneData && session.phone != null) {
                        PhoneToolsScreen(session.phone, settingsNavigator)
                    } else {
                        SettingsScreen(
                            scopedServices,
                            initialPage = route.page.toInitialPage(),
                            onPhoneData = { settingsNavigator.navigate(PhoneToolsRoute) },
                            onExitDemo = shell::exitDemo,
                            onOpen = { settingsNavigator.navigate(SettingsPageRoute(it)) },
                            onBack = settingsNavigator::back,
                            onNavigate = settingsNavigator::navigate,
                            onClose = null,
                        )
                    }
                }
                entry<PairingRoute> {
                    SettingsScreen(
                        scopedServices,
                        initialPage = "pair",
                        onPhoneData = { settingsNavigator.navigate(PhoneToolsRoute) },
                        onExitDemo = shell::exitDemo,
                        onOpen = { settingsNavigator.navigate(SettingsPageRoute(it)) },
                        onBack = settingsNavigator::back,
                        onNavigate = settingsNavigator::navigate,
                        onClose = null,
                    )
                }
                entry<PhoneToolsRoute> {
                    session.phone?.let { PhoneToolsScreen(it, settingsNavigator) }
                        ?: UnavailablePage(stringResource(R.string.app_unavailable_phone_tools), settingsNavigator)
                }
                assistantEntries(settingsNavigator)
                settingsDetailEntries(settingsNavigator, services, askSubscriptions, composeExtensions, conversationPage)
                registerModuleEntries(pageModules, session, settingsNavigator, shell, appContext, uriHandler)
            }
            SettingsSheetPanes(
                settingsSheetStack,
                settingsNavigator::back,
                regular,
                paneDirective,
                hinges,
                settingsEntries,
                paneMeta,
            )
        }
    }
    if (consoleTab) {
        Box(Modifier.fillMaxSize().background(PersonaTheme.palette.background)) { body() }
    } else {
        persona.core.designsystem.JSettingsSheet(onDismiss = onDismissSheet) { body() }
    }
}
