package persona.feature.settings

import android.content.res.Resources
import androidx.compose.foundation.layout.Arrangement
import androidx.compose.foundation.layout.Column
import androidx.compose.foundation.layout.Row
import androidx.compose.foundation.layout.Spacer
import androidx.compose.foundation.layout.height
import androidx.compose.foundation.layout.padding
import androidx.compose.foundation.lazy.LazyListScope
import androidx.compose.material3.Text
import androidx.compose.runtime.Composable
import androidx.compose.runtime.getValue
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.remember
import androidx.compose.runtime.setValue
import androidx.compose.ui.Alignment
import androidx.compose.ui.Modifier
import androidx.compose.ui.platform.LocalResources
import androidx.compose.ui.platform.testTag
import androidx.compose.ui.res.stringResource
import androidx.compose.ui.semantics.Role
import kotlinx.coroutines.CancellationException
import kotlinx.coroutines.flow.MutableStateFlow
import kotlinx.coroutines.flow.StateFlow
import kotlinx.coroutines.flow.asStateFlow
import kotlinx.coroutines.flow.update
import persona.core.contracts.api.AssistantConfig
import persona.core.contracts.api.AssistantConfigUpdate
import persona.core.contracts.api.AssistantManagement
import persona.core.contracts.api.ModelConfiguration
import persona.core.contracts.api.ModelConfigurationDraft
import persona.core.contracts.api.ModelPurpose
import persona.core.contracts.api.ModelRole
import persona.core.contracts.api.ModelRoleSave
import persona.core.contracts.api.ModelRoleSaveInput
import persona.core.contracts.api.ModelRolesView
import persona.core.contracts.api.ModelPurposeSave
import persona.core.contracts.api.PermissionTier
import persona.core.designsystem.AgentPermissionCopy
import persona.core.designsystem.GroupPosition
import persona.core.designsystem.JAction
import persona.core.designsystem.JActionSheet
import persona.core.designsystem.JButton
import persona.core.designsystem.JButtonKind
import persona.core.designsystem.JButtonSize
import persona.core.designsystem.JDialog
import persona.core.designsystem.JGroupItem
import persona.core.designsystem.JNotice
import persona.core.designsystem.JRadio
import persona.core.designsystem.JRow
import persona.core.designsystem.JSectionHeader
import persona.core.designsystem.JTag
import persona.core.designsystem.PersonaTheme
import persona.core.designsystem.Status
import persona.core.designsystem.Tokens
import persona.core.designsystem.icons.PersonaIcons

internal val SUPERVISION_SCOPES = listOf("main_only", "supervised", "all", "off")

internal data class AgentPermissionsUiState(
    val loading: Boolean = false,
    val saving: Boolean = false,
    val agentDefaultPurpose: ModelPurpose? = null,
    val catalogPermissionTier: PermissionTier? = null,
    val config: AssistantConfig? = null,
    val rolesView: ModelRolesView? = null,
    val notice: ResText? = null,
    val noticeError: Boolean = false,
) {
    private val modelConfigHasTier: Boolean
        get() = catalogPermissionTier?.wire?.isNotBlank() == true

    /**
     * Authoritative unified permission tier reported by this manager, preserving [PermissionTier.Unknown]
     * from newer managers without silently coercing it to [PermissionTier.Default]. Null on legacy managers.
     */
    val unifiedTier: PermissionTier?
        get() = catalogPermissionTier?.takeUnless { it.wire.isBlank() }
            ?: config?.effectivePermissionTier

    /** True when the answering manager supports Persona's unified global permission tier (`permission_tier`). */
    val unifiedTierSupported: Boolean
        get() = unifiedTier != null

    /** True once the global permission tier has been explicitly saved on the server. */
    val unifiedTierExplicit: Boolean
        get() = modelConfigHasTier || config?.permissionTierExplicit == true

    /** Canonical selectable tiers supported by this manager (4 tiers on current/intermediate managers; 3 on older 3-tier managers). */
    val unifiedTiers: List<PermissionTier>
        get() = PermissionTier.selectable(
            advertised = config?.permissionTiers,
            currentTier = unifiedTier,
            hasExplicitField = config?.permissionTierExplicit != null,
        )

    val agentDefaultMode: String
        get() = agentDefaultPurpose?.effectivePermission?.mode?.takeIf(String::isNotBlank)
            ?: agentDefaultPurpose?.override?.permissionMode?.takeIf(String::isNotBlank)
            ?: agentDefaultPurpose?.effective?.permissionMode?.takeIf(String::isNotBlank)
            ?: "default"

    val supportsAgentDefault: Boolean
        get() = agentDefaultPurpose?.supports("permission_mode") == true

    val supervisionScope: String?
        get() = config?.let { cfg ->
            cfg.agentCardSupervision?.takeIf(String::isNotBlank)
                ?: cfg.agentCardsToOwner?.let { if (it) "off" else "main_only" }
        }

    val workerRoles: List<Pair<String, ModelRole>>
        get() = rolesView?.roles.orEmpty()
            .filter { (id, role) -> !role.isSystem(id) }
            .entries
            .sortedBy { it.key }
            .map { it.key to it.value }

    val personaPermissionMode: String?
        get() = config?.defaultPermissionMode?.takeIf(String::isNotBlank)

    val personaPermissionUnset: Boolean
        get() = config != null && config.permissionDefaults != null && personaPermissionMode == null

    val hasAnySection: Boolean
        get() = unifiedTierSupported || supportsAgentDefault || supervisionScope != null || workerRoles.isNotEmpty() || config?.permissionDefaults != null
}

/**
 * Loads and updates Agent permission settings:
 * - On unified managers (`permission_tier` present): one authoritative global permission tier selector
 *   plus orthogonal confirmation-request routing (`agent_card_supervision` / legacy `agent_cards_to_owner`).
 * - On legacy managers (`permission_tier` absent): falls back to Agent default permission (`agent.new`),
 *   confirmation request routing, dispatch role exceptions, and Persona's own default permission.
 */
internal class AgentPermissionsModel(
    private val models: ModelConfiguration?,
    private val assistant: AssistantManagement?,
) {
    private val mutable = MutableStateFlow(AgentPermissionsUiState())
    val state: StateFlow<AgentPermissionsUiState> = mutable.asStateFlow()

    val available: Boolean get() = models != null || assistant != null

    suspend fun load() {
        if (!available) return
        mutable.update { it.copy(loading = true) }
        var purpose: ModelPurpose? = mutable.value.agentDefaultPurpose
        var catalogTier: PermissionTier? = mutable.value.catalogPermissionTier
        var config: AssistantConfig? = mutable.value.config
        var roles: ModelRolesView? = mutable.value.rolesView
        try {
            if (models != null) {
                try {
                    val catalog = models.catalog()
                    purpose = catalog.purposes.firstOrNull { it.id == "agent.new" }
                    catalogTier = catalog.permissionTier?.takeUnless { it.wire.isBlank() }
                } catch (cancelled: CancellationException) {
                    throw cancelled
                } catch (_: Throwable) {
                    purpose = null
                    catalogTier = null
                }
            }
            if (assistant != null) {
                try {
                    config = assistant.config()
                } catch (cancelled: CancellationException) {
                    throw cancelled
                } catch (_: Throwable) {
                    config = null
                }
                if (config?.supportsPermissionTier != true && catalogTier == null) {
                    try {
                        roles = assistant.modelRoles()
                    } catch (cancelled: CancellationException) {
                        throw cancelled
                    } catch (_: Throwable) {
                        roles = null
                    }
                } else {
                    roles = null
                }
            }
            mutable.update {
                it.copy(
                    agentDefaultPurpose = purpose,
                    catalogPermissionTier = catalogTier,
                    config = config,
                    rolesView = roles,
                )
            }
        } finally {
            mutable.update { it.copy(loading = false) }
        }
    }

    suspend fun saveUnifiedTier(tier: PermissionTier, confirmFullAccess: Boolean) {
        val api = assistant ?: return
        val currentState = mutable.value
        if (currentState.saving || tier !in currentState.unifiedTiers) return
        if (currentState.unifiedTierExplicit && tier == currentState.unifiedTier) return
        if (tier == PermissionTier.FullAccess && !confirmFullAccess) return
        val expectedManager = currentState.config?.manager?.takeIf(String::isNotBlank)
        mutable.update { it.copy(saving = true, notice = null, noticeError = false) }
        try {
            val update = PermissionTier.updateFor(tier, confirmFullAccess)
            val updated = api.updateConfig(update)
            val ownerMatches = expectedManager == null || updated.manager == expectedManager
            if (!ownerMatches || updated.permissionTier != tier) {
                mutable.update {
                    it.copy(
                        notice = ResText.of(R.string.settings_agent_perm_unified_unconfirmed),
                        noticeError = true,
                    )
                }
                return
            }
            mutable.update {
                it.copy(
                    config = updated.copy(permissionTierExplicit = updated.permissionTierExplicit ?: true),
                    catalogPermissionTier = updated.permissionTier,
                    notice = ResText.of(R.string.settings_agent_perm_unified_saved),
                    noticeError = false,
                )
            }
            load()
        } catch (cancelled: CancellationException) {
            throw cancelled
        } catch (_: Throwable) {
            mutable.update { it.copy(notice = ResText.of(R.string.settings_agent_perm_save_failed), noticeError = true) }
        } finally {
            mutable.update { it.copy(saving = false) }
        }
    }

    suspend fun saveAgentDefaultMode(mode: String) {
        val api = models ?: return
        val purpose = mutable.value.agentDefaultPurpose ?: return
        if (mutable.value.saving) return
        mutable.update { it.copy(saving = true, notice = null, noticeError = false) }
        try {
            val draft = ModelConfigurationDraft.from(purpose).copy(permissionMode = mode)
            when (val result = api.save(purpose, draft)) {
                is ModelPurposeSave.Saved -> {
                    mutable.update { it.copy(agentDefaultPurpose = result.detail.purpose) }
                }
                ModelPurposeSave.Conflict -> {
                    mutable.update { it.copy(notice = ResText.of(R.string.settings_agent_perm_conflict), noticeError = true) }
                    load()
                }
            }
        } catch (cancelled: CancellationException) {
            throw cancelled
        } catch (_: Throwable) {
            mutable.update { it.copy(notice = ResText.of(R.string.settings_agent_perm_save_failed), noticeError = true) }
        } finally {
            mutable.update { it.copy(saving = false) }
        }
    }

    suspend fun saveSupervisionScope(scope: String) {
        val api = assistant ?: return
        val config = mutable.value.config ?: return
        if (mutable.value.saving || scope !in SUPERVISION_SCOPES) return
        mutable.update { it.copy(saving = true, notice = null, noticeError = false) }
        try {
            val update = if (config.agentCardSupervision != null) {
                AssistantConfigUpdate(agentCardSupervision = scope)
            } else {
                AssistantConfigUpdate(agentCardsToOwner = scope == "off")
            }
            val updated = api.updateConfig(update)
            mutable.update { it.copy(config = updated) }
        } catch (cancelled: CancellationException) {
            throw cancelled
        } catch (_: Throwable) {
            mutable.update { it.copy(notice = ResText.of(R.string.settings_agent_perm_save_failed), noticeError = true) }
        } finally {
            mutable.update { it.copy(saving = false) }
        }
    }

    suspend fun savePersonaDefaultMode(mode: String) {
        val api = assistant ?: return
        if (mutable.value.saving) return
        mutable.update { it.copy(saving = true, notice = null, noticeError = false) }
        try {
            val updated = api.updateConfig(AssistantConfigUpdate(defaultPermissionMode = mode))
            mutable.update { it.copy(config = updated) }
        } catch (cancelled: CancellationException) {
            throw cancelled
        } catch (_: Throwable) {
            mutable.update { it.copy(notice = ResText.of(R.string.settings_agent_perm_save_failed), noticeError = true) }
        } finally {
            mutable.update { it.copy(saving = false) }
        }
    }

    suspend fun saveRolePermission(roleId: String, mode: String?) {
        val api = assistant ?: return
        val view = mutable.value.rolesView ?: return
        val role = view.roles[roleId] ?: return
        if (mutable.value.saving || role.tier.readonly == true) return
        mutable.update { it.copy(saving = true, notice = null, noticeError = false) }
        try {
            val updatedTier = role.tier.copy(permissionMode = mode?.takeIf(String::isNotBlank))
            when (val result = api.saveModelRole(roleId, ModelRoleSaveInput(revision = view.revision, tier = updatedTier))) {
                is ModelRoleSave.Saved -> mutable.update { it.copy(rolesView = result.view) }
                ModelRoleSave.Conflict -> {
                    mutable.update { it.copy(notice = ResText.of(R.string.settings_agent_perm_conflict), noticeError = true) }
                    load()
                }
            }
        } catch (cancelled: CancellationException) {
            throw cancelled
        } catch (_: Throwable) {
            mutable.update { it.copy(notice = ResText.of(R.string.settings_agent_perm_save_failed), noticeError = true) }
        } finally {
            mutable.update { it.copy(saving = false) }
        }
    }
}

internal fun unifiedPermissionTierLabel(tier: PermissionTier, res: Resources): String = when (tier) {
    PermissionTier.Default -> res.getString(R.string.settings_agent_perm_unified_tier_default)
    PermissionTier.AcceptEdits -> res.getString(R.string.settings_agent_perm_unified_tier_accept_edits)
    PermissionTier.Auto -> res.getString(R.string.settings_agent_perm_unified_tier_auto)
    PermissionTier.FullAccess -> res.getString(R.string.settings_agent_perm_unified_tier_full)
    is PermissionTier.Unknown -> tier.wire
}

@Composable
internal fun unifiedPermissionTierLabel(tier: PermissionTier): String = when (tier) {
    PermissionTier.Default -> stringResource(R.string.settings_agent_perm_unified_tier_default)
    PermissionTier.AcceptEdits -> stringResource(R.string.settings_agent_perm_unified_tier_accept_edits)
    PermissionTier.Auto -> stringResource(R.string.settings_agent_perm_unified_tier_auto)
    PermissionTier.FullAccess -> stringResource(R.string.settings_agent_perm_unified_tier_full)
    is PermissionTier.Unknown -> tier.wire
}

@Composable
internal fun unifiedPermissionTierDetail(tier: PermissionTier): String = when (tier) {
    PermissionTier.Default -> stringResource(R.string.settings_agent_perm_unified_ask_detail)
    PermissionTier.AcceptEdits -> stringResource(R.string.settings_agent_perm_unified_accept_edits_detail)
    PermissionTier.Auto -> stringResource(R.string.settings_agent_perm_unified_auto_detail)
    PermissionTier.FullAccess -> stringResource(R.string.settings_agent_perm_unified_full_detail)
    is PermissionTier.Unknown -> stringResource(R.string.settings_agent_perm_unified_unknown_notice, tier.wire)
}

internal fun supervisionScopeLabel(scope: String, res: Resources): String = when (scope) {
    "supervised" -> res.getString(R.string.settings_agent_perm_supervision_supervised)
    "all" -> res.getString(R.string.settings_agent_perm_supervision_all)
    "off" -> res.getString(R.string.settings_agent_perm_supervision_off)
    else -> res.getString(R.string.settings_agent_perm_supervision_main_only)
}

internal fun roleDisplayName(roleId: String, role: ModelRole): String =
    role.tier.displayName?.takeIf(String::isNotBlank) ?: roleId

internal fun LazyListScope.agentPermissionsSections(
    state: AgentPermissionsUiState,
    personaExpanded: Boolean,
    onTogglePersonaExpanded: () -> Unit,
    onPickAgentDefault: () -> Unit,
    onPickSupervision: () -> Unit,
    onPickRole: (String) -> Unit,
    onResetRole: (String) -> Unit,
    onPickPersonaDefault: () -> Unit,
    onSelectUnifiedTier: (PermissionTier) -> Unit = {},
) {
    if (!state.hasAnySection) return
    val enabled = !state.saving

    state.notice?.let { notice ->
        item("agent-perm-notice") {
            JNotice(
                notice.text(),
                status = if (state.noticeError) Status.NeedsYou else Status.Unknown,
                modifier = Modifier.testTag("agent-perm-notice"),
            )
        }
    }

    val currentTier = state.unifiedTier
    if (currentTier != null) {
        val tiers = state.unifiedTiers
        val explicit = state.unifiedTierExplicit
        item("unified-perm-header") {
            JSectionHeader(stringResource(R.string.settings_agent_perm_unified_title))
        }
        item("unified-perm-scope") {
            SettingsCaption(
                stringResource(R.string.settings_agent_perm_unified_scope),
                modifier = Modifier.testTag("unified-permission-tier"),
            )
        }
        if (currentTier is PermissionTier.Unknown) {
            item("unified-perm-unknown") {
                Spacer(Modifier.height(Tokens.Space.s))
                JNotice(
                    text = stringResource(R.string.settings_agent_perm_unified_unknown_notice, currentTier.wire),
                    status = Status.NeedsYou,
                    modifier = Modifier.testTag("unified-permission-tier-unknown"),
                )
            }
        } else if (!explicit) {
            item("unified-perm-unpersisted") {
                Spacer(Modifier.height(Tokens.Space.s))
                val label = unifiedPermissionTierLabel(currentTier)
                JNotice(
                    text = stringResource(R.string.settings_agent_perm_unified_unpersisted_hint),
                    status = Status.Unknown,
                    actionLabel = stringResource(R.string.settings_agent_perm_unified_unpersisted_action, label),
                    onAction = if (enabled) ({ onSelectUnifiedTier(currentTier) }) else null,
                    modifier = Modifier.testTag("unified-permission-tier-unpersisted"),
                )
            }
        }
        tiers.forEachIndexed { index, option ->
            val selected = option == currentTier
            val canTap = enabled && (!explicit || !selected)
            item("unified-perm-tier-${option.wire}") {
                JGroupItem(
                    GroupPosition.of(index, tiers.size),
                    modifier = Modifier.padding(top = if (index == 0) Tokens.Space.s else Tokens.Space.flush),
                ) {
                    JRow(
                        title = unifiedPermissionTierLabel(option),
                        subtitle = unifiedPermissionTierDetail(option),
                        subtitleLines = Int.MAX_VALUE,
                        titleLines = 2,
                        leading = { JRadio(selected = selected, onClick = null, enabled = enabled) },
                        chevron = false,
                        selected = selected,
                        enabled = enabled,
                        role = Role.RadioButton,
                        modifier = Modifier.testTag("unified-permission-tier-${option.wire}"),
                        onClick = if (canTap) ({ onSelectUnifiedTier(option) }) else null,
                    )
                }
            }
        }
        if (currentTier == PermissionTier.FullAccess) {
            item("unified-perm-full-warning") {
                Spacer(Modifier.height(Tokens.Space.s))
                JNotice(
                    text = stringResource(R.string.settings_agent_perm_unified_full_warning),
                    status = Status.NeedsYou,
                    modifier = Modifier.testTag("unified-permission-tier-full-warning"),
                )
            }
        }

        state.supervisionScope?.let { scope ->
            supervisionScopeSection(scope, enabled, onPickSupervision)
        }
        return
    }

    if (state.supportsAgentDefault) {
        item("agent-perm-default-header") {
            JSectionHeader(stringResource(R.string.settings_agent_perm_default_header))
        }
        item("agent-perm-default-row") {
            JGroupItem(GroupPosition.Single) {
                JRow(
                    title = stringResource(R.string.settings_agent_perm_default_row),
                    value = AgentPermissionCopy.modeLabel(state.agentDefaultMode),
                    subtitle = AgentPermissionCopy.modeDescription(state.agentDefaultMode),
                    leadingIcon = PersonaIcons.privacy,
                    enabled = enabled,
                    modifier = Modifier.testTag("agent-perm-default"),
                    onClick = onPickAgentDefault,
                )
            }
        }
        item("agent-perm-default-caption") {
            SettingsCaption(stringResource(R.string.settings_agent_perm_default_caption))
        }
    }

    state.supervisionScope?.let { scope ->
        supervisionScopeSection(scope, enabled, onPickSupervision)
    }

    val roles = state.workerRoles
    if (roles.isNotEmpty()) {
        item("agent-perm-roles-header") {
            JSectionHeader(stringResource(R.string.settings_agent_perm_roles_header))
        }
        roles.forEachIndexed { index, (roleId, role) ->
            item("agent-perm-role-$roleId") {
                val readonly = role.tier.readonly == true
                val overrideMode = role.tier.permissionMode?.takeIf(String::isNotBlank)
                val isException = !readonly && overrideMode != null && overrideMode != state.agentDefaultMode
                val isStricter = isException && AgentPermissionCopy.isStricterThanDefault(overrideMode, state.agentDefaultMode)
                val effectiveMode = overrideMode ?: state.agentDefaultMode
                val defaultLabel = AgentPermissionCopy.modeLabel(state.agentDefaultMode)
                val subtitleText = when {
                    readonly -> stringResource(R.string.settings_agent_perm_role_readonly)
                    overrideMode == null -> stringResource(R.string.settings_agent_perm_role_follows, defaultLabel)
                    isStricter -> stringResource(R.string.settings_agent_perm_role_stricter)
                    else -> AgentPermissionCopy.modeDescription(effectiveMode)
                }
                JGroupItem(GroupPosition.of(index, roles.size)) {
                    Column(verticalArrangement = Arrangement.spacedBy(Tokens.Space.xs)) {
                        JRow(
                            title = roleDisplayName(roleId, role),
                            value = AgentPermissionCopy.modeLabel(effectiveMode),
                            subtitle = subtitleText,
                            leadingIcon = PersonaIcons.agents,
                            enabled = enabled && !readonly,
                            chevron = !readonly,
                            modifier = Modifier.testTag("agent-perm-role-$roleId"),
                            onClick = if (!readonly) ({ onPickRole(roleId) }) else null,
                        )
                        if (isException) {
                            Row(
                                modifier = Modifier.padding(start = Tokens.Space.l, end = Tokens.Space.m, bottom = Tokens.Space.s),
                                verticalAlignment = Alignment.CenterVertically,
                                horizontalArrangement = Arrangement.spacedBy(Tokens.Space.s),
                            ) {
                                JTag(
                                    stringResource(R.string.settings_agent_perm_role_exception),
                                    status = if (isStricter) Status.Unknown else Status.NeedsYou,
                                )
                                JButton(
                                    text = stringResource(R.string.settings_agent_perm_role_follow_default),
                                    onClick = { onResetRole(roleId) },
                                    kind = JButtonKind.Quiet,
                                    size = JButtonSize.Small,
                                    enabled = enabled,
                                    modifier = Modifier.testTag("agent-perm-role-reset-$roleId"),
                                )
                            }
                        }
                    }
                }
            }
        }
    }

    if (state.config?.permissionDefaults != null) {
        val unset = state.personaPermissionUnset
        val expanded = personaExpanded || unset
        item("agent-perm-persona-header") {
            JSectionHeader(stringResource(R.string.settings_agent_perm_persona_header))
        }
        item("agent-perm-persona-toggle") {
            val modeLabel = state.personaPermissionMode?.let { AgentPermissionCopy.modeLabel(it) }
                ?: stringResource(R.string.settings_agent_perm_persona_unset)
            JGroupItem(GroupPosition.Single) {
                JRow(
                    title = stringResource(R.string.settings_agent_perm_persona_row),
                    value = modeLabel,
                    subtitle = if (expanded) stringResource(R.string.settings_agent_perm_persona_caption) else null,
                    leadingIcon = PersonaIcons.ai,
                    enabled = enabled,
                    modifier = Modifier.testTag("agent-perm-persona"),
                    onClick = if (expanded) onPickPersonaDefault else onTogglePersonaExpanded,
                )
            }
        }
        if (expanded && unset) {
            item("agent-perm-persona-unset") {
                Spacer(Modifier.height(Tokens.Space.xs))
                JNotice(
                    stringResource(R.string.settings_agent_perm_persona_unset_warning),
                    status = Status.NeedsYou,
                    modifier = Modifier.testTag("agent-perm-persona-warning"),
                )
            }
        }
    }
}

private fun LazyListScope.supervisionScopeSection(
    scope: String,
    enabled: Boolean,
    onPickSupervision: () -> Unit,
) {
    item("agent-perm-supervision-header") {
        JSectionHeader(stringResource(R.string.settings_agent_perm_supervision_header))
    }
    item("agent-perm-supervision-row") {
        val resources = LocalResources.current
        JGroupItem(GroupPosition.Single) {
            JRow(
                title = stringResource(R.string.settings_agent_perm_supervision_row),
                subtitle = supervisionScopeLabel(scope, resources),
                leadingIcon = PersonaIcons.askFirst,
                enabled = enabled,
                modifier = Modifier.testTag("agent-perm-supervision"),
                onClick = onPickSupervision,
            )
        }
    }
    item("agent-perm-supervision-caption") {
        SettingsCaption(stringResource(R.string.settings_agent_perm_supervision_caption))
    }
}

/** Second-step owner confirmation required before escalating the unified permission tier to Full access. */
@Composable
internal fun UnifiedFullAccessConfirmDialog(
    busy: Boolean,
    onConfirm: () -> Unit,
    onDismiss: () -> Unit,
) {
    JDialog(
        onDismiss = onDismiss,
        title = stringResource(R.string.settings_agent_perm_unified_full_confirm_title),
        text = stringResource(R.string.settings_agent_perm_unified_full_confirm_intro),
        confirm = stringResource(R.string.settings_agent_perm_unified_full_confirm_action) to onConfirm,
        confirmEnabled = !busy,
        confirmLoading = busy,
    ) {
        Column(
            modifier = Modifier.testTag("unified-full-access-confirm"),
            verticalArrangement = Arrangement.spacedBy(Tokens.Space.xs),
        ) {
            Text(
                stringResource(R.string.settings_agent_perm_unified_full_confirm_boundary_secrets),
                style = PersonaTheme.type.caption,
                color = PersonaTheme.palette.ink2,
            )
            Text(
                stringResource(R.string.settings_agent_perm_unified_full_confirm_boundary_readonly),
                style = PersonaTheme.type.caption,
                color = PersonaTheme.palette.ink2,
            )
            Text(
                stringResource(R.string.settings_agent_perm_unified_full_confirm_boundary_downgrade),
                style = PersonaTheme.type.caption,
                color = PersonaTheme.palette.ink2,
            )
        }
    }
}

internal sealed interface AgentPermissionSheet {
    data object AgentDefault : AgentPermissionSheet
    data object Supervision : AgentPermissionSheet
    data object PersonaDefault : AgentPermissionSheet
    data class Role(val id: String, val label: String) : AgentPermissionSheet
}

@Composable
internal fun AgentPermissionActionSheets(
    sheet: AgentPermissionSheet?,
    state: AgentPermissionsUiState,
    onDismiss: () -> Unit,
    onSelectAgentDefault: (String) -> Unit,
    onSelectSupervision: (String) -> Unit,
    onSelectRole: (String, String?) -> Unit,
    onSelectPersonaDefault: (String) -> Unit,
) {
    val resources = LocalResources.current
    when (sheet) {
        null -> Unit
        AgentPermissionSheet.AgentDefault -> {
            val actions = AgentPermissionCopy.standardModes.map { mode ->
                JAction(
                    AgentPermissionCopy.modeLabel(mode, resources),
                    subtitle = AgentPermissionCopy.modeDescription(mode, resources),
                ) { onSelectAgentDefault(mode) }
            }
            JActionSheet(actions, onDismiss, title = stringResource(R.string.settings_agent_perm_sheet_default_title))
        }
        AgentPermissionSheet.Supervision -> {
            val scopes = if (state.config?.agentCardSupervision != null) SUPERVISION_SCOPES else listOf("main_only", "off")
            val actions = scopes.map { scope ->
                JAction(supervisionScopeLabel(scope, resources)) { onSelectSupervision(scope) }
            }
            JActionSheet(actions, onDismiss, title = stringResource(R.string.settings_agent_perm_supervision_header))
        }
        AgentPermissionSheet.PersonaDefault -> {
            val actions = AgentPermissionCopy.standardModes.map { mode ->
                JAction(
                    AgentPermissionCopy.modeLabel(mode, resources),
                    subtitle = AgentPermissionCopy.modeDescription(mode, resources),
                ) { onSelectPersonaDefault(mode) }
            }
            JActionSheet(actions, onDismiss, title = stringResource(R.string.settings_agent_perm_sheet_persona_title))
        }
        is AgentPermissionSheet.Role -> {
            val actions = listOf(
                JAction(
                    stringResource(R.string.settings_agent_perm_role_follow_default),
                    subtitle = stringResource(
                        R.string.settings_agent_perm_role_follows,
                        AgentPermissionCopy.modeLabel(state.agentDefaultMode, resources),
                    ),
                ) { onSelectRole(sheet.id, null) },
            ) + AgentPermissionCopy.standardModes.map { mode ->
                JAction(
                    AgentPermissionCopy.modeLabel(mode, resources),
                    subtitle = AgentPermissionCopy.modeDescription(mode, resources),
                ) { onSelectRole(sheet.id, mode) }
            }
            JActionSheet(actions, onDismiss, title = stringResource(R.string.settings_agent_perm_sheet_role_title, sheet.label))
        }
    }
}
