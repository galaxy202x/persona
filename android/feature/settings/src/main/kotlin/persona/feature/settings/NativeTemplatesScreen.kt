package persona.feature.settings

import android.content.res.Resources
import androidx.compose.foundation.layout.Arrangement
import androidx.compose.foundation.layout.Column
import androidx.compose.foundation.layout.Row
import androidx.compose.foundation.layout.Spacer
import androidx.compose.foundation.layout.fillMaxWidth
import androidx.compose.foundation.layout.padding
import androidx.compose.foundation.layout.width
import androidx.compose.material3.Text
import androidx.compose.runtime.Composable
import androidx.compose.runtime.LaunchedEffect
import androidx.compose.runtime.collectAsState
import androidx.compose.runtime.getValue
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.remember
import androidx.compose.runtime.setValue
import androidx.compose.ui.Alignment
import androidx.compose.ui.Modifier
import androidx.compose.ui.platform.LocalContext
import androidx.compose.ui.platform.LocalResources
import androidx.compose.ui.platform.testTag
import androidx.compose.ui.res.pluralStringResource
import androidx.compose.ui.res.stringResource
import persona.core.designsystem.AppLanguages
import persona.core.designsystem.FeedbackStyle
import persona.core.designsystem.GroupPosition
import persona.core.designsystem.JButton
import persona.core.designsystem.JButtonKind
import persona.core.designsystem.JCard
import persona.core.designsystem.JGroupItem
import persona.core.designsystem.JListPage
import persona.core.designsystem.JNotice
import persona.core.designsystem.JRow
import persona.core.designsystem.JSectionHeader
import persona.core.designsystem.JTextField
import persona.core.designsystem.LocalAppFeedback
import persona.core.designsystem.LocalNativeTemplateStore
import persona.core.designsystem.NativeTemplateItem
import persona.core.designsystem.NativeTemplatePlanCopy
import persona.core.designsystem.NativeTemplateRequests
import persona.core.designsystem.NativeTemplateStore
import persona.core.designsystem.NavItem
import persona.core.designsystem.PersonaTemplate
import persona.core.designsystem.PersonaTemplateParseException
import persona.core.designsystem.PersonaTheme
import persona.core.designsystem.Status
import persona.core.designsystem.Tokens
import persona.core.designsystem.icons.PersonaIcons

/** Opt-in native Agent console tab key for Settings (#40371). */
const val AGENT_CONSOLE_SETTINGS_TAB_KEY = "Settings"

/**
 * Builds the three native tabs for the opt-in Agent console template (#40371, aligned with iOS #17129):
 * Main chat, Agents, and Settings. Never shown until a user explicitly applies a template.
 */
fun buildAgentConsoleTabItems(
    mainChatKey: String,
    mainChatLabel: String,
    mainChatBadge: Int,
    agentsKey: String,
    agentsLabel: String,
    agentsBadge: Int,
    settingsLabel: String,
): List<NavItem> = listOf(
    NavItem(mainChatKey, mainChatLabel, PersonaIcons.ai, mainChatBadge),
    NavItem(agentsKey, agentsLabel, PersonaIcons.allMachines, agentsBadge),
    NavItem(AGENT_CONSOLE_SETTINGS_TAB_KEY, settingsLabel, PersonaIcons.settings, 0),
)

internal fun templatePlanCopy(resources: Resources): NativeTemplatePlanCopy = NativeTemplatePlanCopy(
    agentConsoleTitle = resources.getString(R.string.settings_templates_item_console),
    onLabel = resources.getString(R.string.settings_templates_state_on),
    offLabel = resources.getString(R.string.settings_templates_state_off),
    consoleNote = resources.getString(R.string.settings_templates_item_console_note),
    mainChatTitle = resources.getString(R.string.settings_templates_item_main_chat),
    mainChatBefore = resources.getString(R.string.settings_templates_before_everything),
    mainChatAfter = resources.getString(R.string.settings_templates_after_plain_chat),
    agentsTitle = resources.getString(R.string.settings_templates_item_agents),
    agentsBefore = resources.getString(R.string.settings_templates_before_everything),
    agentsAfter = resources.getString(R.string.settings_templates_after_active_agents),
    settingsTitle = resources.getString(R.string.settings_templates_item_settings),
    settingsBefore = resources.getString(R.string.settings_templates_before_every_category),
    settingsAfter = resources.getString(R.string.settings_templates_after_short_settings),
    hubNavigationTitle = resources.getString(R.string.settings_templates_item_hub_navigation),
    hubNavigationNote = resources.getString(R.string.settings_templates_item_hub_navigation_note),
    extensionsTitle = resources.getString(R.string.settings_templates_item_extensions),
    extensionsNote = resources.getString(R.string.settings_templates_item_extensions_note),
    assistantSettingsTitle = resources.getString(R.string.settings_templates_item_server_settings),
    assistantSettingsNote = resources.getString(R.string.settings_templates_item_server_settings_note),
)

internal fun templateErrorText(resources: Resources, error: PersonaTemplate.ParseError): String = when (error) {
    PersonaTemplate.ParseError.Empty -> resources.getString(R.string.settings_templates_error_empty)
    PersonaTemplate.ParseError.InvalidJson -> resources.getString(R.string.settings_templates_error_invalid_json)
    PersonaTemplate.ParseError.InvalidBase64,
    PersonaTemplate.ParseError.NoTemplateParameter,
    -> resources.getString(R.string.settings_templates_error_invalid_link)
    PersonaTemplate.ParseError.NotObject -> resources.getString(R.string.settings_templates_error_not_object)
    PersonaTemplate.ParseError.Version -> resources.getString(R.string.settings_templates_error_version)
    PersonaTemplate.ParseError.Id -> resources.getString(R.string.settings_templates_error_id)
    PersonaTemplate.ParseError.Name -> resources.getString(R.string.settings_templates_error_name)
    is PersonaTemplate.ParseError.UnknownPart -> resources.getString(R.string.settings_templates_error_unknown_part, error.part)
    is PersonaTemplate.ParseError.BrowserSetting -> resources.getString(R.string.settings_templates_error_browser_setting, error.part)
    PersonaTemplate.ParseError.TooLarge -> resources.getString(R.string.settings_templates_error_too_large)
}

/**
 * Entry row rendered inside Settings › Agents (#40371) for opening the native Templates screen.
 * Lives in an audited page-root file under `android/feature/settings/`.
 */
@Composable
internal fun AgentTemplatesEntry(onOpen: () -> Unit) {
    val context = LocalContext.current
    val store = LocalNativeTemplateStore.current ?: remember(context) { NativeTemplateStore(context) }
    val state by store.state.collectAsState()
    Column(Modifier.padding(top = Tokens.Space.l)) {
        JGroupItem(GroupPosition.Single) {
            JRow(
                title = stringResource(R.string.settings_templates_title),
                subtitle = stringResource(R.string.settings_templates_entry_subtitle),
                leadingIcon = PersonaIcons.options,
                value = state.templateName.takeIf { state.enabled && it.isNotBlank() },
                titleLines = 2,
                subtitleLines = 3,
                onClick = onOpen,
                modifier = Modifier.testTag("settings-templates"),
            )
        }
    }
}

/**
 * Settings › Agents › Templates (#40371, aligned with iOS `NativeTemplatesView` #17129):
 * import a shared template link or JSON, review every change and unsupported part before applying,
 * apply locally on this device, or restore Default.
 */
@Composable
fun NativeTemplatesScreen(
    onBack: () -> Unit,
    storeOverride: NativeTemplateStore? = null,
    initialInput: String = "",
    onApplied: (() -> Unit)? = null,
) {
    val context = LocalContext.current
    val resources = LocalResources.current
    val feedback = LocalAppFeedback.current
    val store = storeOverride ?: LocalNativeTemplateStore.current ?: remember(context) { NativeTemplateStore(context) }
    val storeState by store.state.collectAsState()
    val language = remember(context) { AppLanguages.shown(context).tag ?: "en" }
    val planCopy = remember(resources) { templatePlanCopy(resources) }

    var input by remember(initialInput) { mutableStateOf(initialInput) }
    var candidate by remember { mutableStateOf<PersonaTemplate?>(null) }
    var plan by remember { mutableStateOf<List<NativeTemplateItem>>(emptyList()) }
    var error by remember { mutableStateOf<String?>(null) }
    var applied by remember { mutableStateOf(false) }

    fun read(raw: String) {
        try {
            val parsed = PersonaTemplate.parse(raw)
            candidate = parsed
            plan = store.plan(parsed, planCopy)
            error = null
            applied = false
        } catch (ex: PersonaTemplateParseException) {
            candidate = null
            plan = emptyList()
            error = templateErrorText(resources, ex.kind)
        }
    }

    val pendingLink = NativeTemplateRequests.pending.value
    val pendingGen = NativeTemplateRequests.generation.longValue
    LaunchedEffect(initialInput, pendingLink, pendingGen) {
        val fromRequest = NativeTemplateRequests.take()
        if (fromRequest != null) {
            input = fromRequest
            read(fromRequest)
        } else if (initialInput.isNotBlank() && candidate == null && error == null) {
            read(initialInput)
        }
    }

    val defaultTitle = stringResource(R.string.settings_templates_default_title)
    val defaultDetail = stringResource(R.string.settings_templates_default_detail)
    val unsupportedApplyError = stringResource(R.string.settings_templates_error_apply_unsupported)
    val appliedToast = stringResource(R.string.settings_templates_applied)

    JListPage(
        title = stringResource(R.string.settings_templates_title),
        onBack = onBack,
        modifier = Modifier.testTag("native-templates"),
    ) {
        val active = candidate
        if (active == null) {
            item("templates-import-header") {
                JSectionHeader(stringResource(R.string.settings_templates_title))
            }
            item("templates-import-field") {
                JCard {
                    Column(verticalArrangement = Arrangement.spacedBy(Tokens.Space.m)) {
                        JTextField(
                            value = input,
                            onValueChange = { input = it; error = null },
                            placeholder = stringResource(R.string.settings_templates_input_placeholder),
                            minLines = 3,
                            maxLines = 8,
                            monospace = true,
                            autofill = false,
                            modifier = Modifier.fillMaxWidth().testTag("template-input"),
                        )
                        JButton(
                            text = stringResource(R.string.settings_templates_preview),
                            onClick = { read(input) },
                            enabled = input.trim().isNotEmpty(),
                            modifier = Modifier.fillMaxWidth().testTag("template-preview"),
                        )
                    }
                }
            }
            if (error != null) {
                item("templates-error") {
                    JNotice(
                        text = error!!,
                        status = Status.NeedsYou,
                        modifier = Modifier.padding(top = Tokens.Space.s).testTag("template-error"),
                    )
                }
            } else {
                item("templates-import-footer") {
                    SettingsCaption(
                        stringResource(R.string.settings_templates_import_footer),
                        Modifier.padding(top = Tokens.Space.s),
                    )
                }
            }
            item("templates-builtin-header") {
                JSectionHeader(
                    stringResource(R.string.settings_templates_builtin),
                    Modifier.padding(top = Tokens.Space.l),
                )
            }
            item("templates-default") {
                JGroupItem(if (storeState.enabled) GroupPosition.of(0, 2) else GroupPosition.Single) {
                    JRow(
                        title = defaultTitle,
                        subtitle = defaultDetail,
                        subtitleLines = 3,
                        onClick = {
                            candidate = PersonaTemplate.Default
                            plan = store.plan(PersonaTemplate.Default, planCopy)
                            error = null
                            applied = false
                        },
                        modifier = Modifier.testTag("template-default"),
                    )
                }
            }
            if (storeState.enabled) {
                item("templates-in-use") {
                    JGroupItem(GroupPosition.of(1, 2)) {
                        JRow(
                            title = stringResource(R.string.settings_templates_in_use),
                            value = storeState.templateName.ifBlank { stringResource(R.string.settings_templates_item_console) },
                            chevron = false,
                        )
                    }
                }
            }
        } else {
            val headerTitle = active.title(language, defaultTitle)
            val detailText = active.detail(language, defaultDetail)
            item("templates-preview-header") {
                JSectionHeader(headerTitle)
            }
            if (detailText.isNotBlank()) {
                item("templates-preview-detail") {
                    SettingsCaption(detailText, Modifier.padding(bottom = Tokens.Space.s))
                }
            }
            if (!active.isDefault) {
                item("templates-import-notice") {
                    JNotice(
                        text = stringResource(R.string.settings_templates_import_review_notice),
                        modifier = Modifier.padding(bottom = Tokens.Space.s),
                    )
                }
            }
            val visible = plan.filter { it.status != NativeTemplateItem.Status.Unchanged }
            val already = plan.size - visible.size
            visible.forEachIndexed { index, item ->
                item("template-item-${item.id}") {
                    JGroupItem(GroupPosition.of(index, visible.size)) {
                        TemplatePlanRow(item)
                    }
                }
            }
            if (already > 0) {
                item("templates-already-set") {
                    SettingsCaption(
                        pluralStringResource(R.plurals.settings_templates_already_set, already, already),
                        Modifier.padding(top = Tokens.Space.s),
                    )
                }
            }
            if (visible.isEmpty() && already > 0) {
                item("templates-no-change") {
                    SettingsCaption(
                        stringResource(R.string.settings_templates_changes_nothing),
                        Modifier.padding(top = Tokens.Space.xs),
                    )
                }
            }
            if (error != null) {
                item("templates-apply-error") {
                    JNotice(
                        text = error!!,
                        status = Status.NeedsYou,
                        modifier = Modifier.padding(top = Tokens.Space.s).testTag("template-error"),
                    )
                }
            }
            val canApply = applied || plan.any { it.status == NativeTemplateItem.Status.Change }
            item("templates-preview-actions") {
                Row(
                    modifier = Modifier.fillMaxWidth().padding(top = Tokens.Space.l),
                    horizontalArrangement = Arrangement.spacedBy(Tokens.Space.m),
                ) {
                    JButton(
                        text = stringResource(R.string.settings_templates_cancel),
                        onClick = {
                            candidate = null
                            plan = emptyList()
                            error = null
                            applied = false
                        },
                        kind = JButtonKind.Secondary,
                        modifier = Modifier.weight(1f).testTag("template-cancel"),
                    )
                    JButton(
                        text = stringResource(
                            if (applied) R.string.settings_templates_done else R.string.settings_templates_apply,
                        ),
                        onClick = {
                            if (applied) {
                                candidate = null
                                plan = emptyList()
                                error = null
                                applied = false
                            } else {
                                if (!store.apply(active, language)) {
                                    error = unsupportedApplyError
                                } else {
                                    error = null
                                    applied = true
                                    NativeTemplateRequests.clear()
                                    feedback?.notice(appliedToast, style = FeedbackStyle.Info)
                                    onApplied?.invoke()
                                }
                            }
                        },
                        enabled = canApply,
                        modifier = Modifier.weight(1f).testTag("template-apply"),
                    )
                }
            }
        }
    }
}

@Composable
private fun TemplatePlanRow(item: NativeTemplateItem) {
    val palette = PersonaTheme.palette
    val unsupported = item.status == NativeTemplateItem.Status.Unsupported
    Column(
        modifier = Modifier
            .fillMaxWidth()
            .padding(horizontal = Tokens.Space.l, vertical = Tokens.Space.m)
            .testTag("template-plan-${item.id}"),
        verticalArrangement = Arrangement.spacedBy(Tokens.Space.xs),
    ) {
        Row(
            modifier = Modifier.fillMaxWidth(),
            verticalAlignment = Alignment.CenterVertically,
        ) {
            Text(
                text = item.title,
                style = PersonaTheme.type.body,
                color = palette.ink,
                modifier = Modifier.weight(1f),
            )
            Spacer(Modifier.width(Tokens.Space.s))
            Text(
                text = stringResource(
                    if (unsupported) R.string.settings_templates_not_applied
                    else R.string.settings_templates_will_change,
                ),
                style = PersonaTheme.type.caption,
                color = if (unsupported) palette.ink3 else palette.accent,
            )
        }
        if (!unsupported && (item.before.isNotEmpty() || item.after.isNotEmpty())) {
            Text(
                text = "${item.before} → ${item.after}",
                style = PersonaTheme.type.caption,
                color = palette.ink2,
            )
        }
        item.note?.takeIf { it.isNotBlank() }?.let { note ->
            Text(
                text = note,
                style = PersonaTheme.type.caption,
                color = palette.ink3,
            )
        }
    }
}
