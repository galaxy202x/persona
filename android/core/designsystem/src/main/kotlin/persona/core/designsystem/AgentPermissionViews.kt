package persona.core.designsystem

import android.content.res.Resources
import androidx.compose.foundation.background
import androidx.compose.foundation.border
import androidx.compose.foundation.layout.Arrangement
import androidx.compose.foundation.layout.Column
import androidx.compose.foundation.layout.ExperimentalLayoutApi
import androidx.compose.foundation.layout.FlowRow
import androidx.compose.foundation.layout.Row
import androidx.compose.foundation.layout.fillMaxWidth
import androidx.compose.foundation.layout.padding
import androidx.compose.material3.Text
import androidx.compose.runtime.Composable
import androidx.compose.runtime.getValue
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.remember
import androidx.compose.runtime.setValue
import androidx.compose.ui.Alignment
import androidx.compose.ui.Modifier
import androidx.compose.ui.draw.clip
import androidx.compose.ui.platform.testTag
import androidx.compose.ui.res.stringResource
import androidx.compose.ui.text.style.TextOverflow

/** Where an execution permission row is shown; blocked copy follows the surface the owner is reading. */
enum class ExecutionPermissionSurface { Plan, Decision }

/**
 * Shared Agent permission UX copy and confirmation box used across Chat decisions, Tasks kernel detail,
 * batch plan previews, and Settings. Uses only [Tokens] and [PersonaTheme] design values.
 */
object AgentPermissionCopy {
    /** Unified display modes offered for Agent default and role permission pickers. */
    val standardModes: List<String> = listOf("default", "auto", "bypassPermissions")

    /** Severity order for comparing whether a role permission is stricter than the Agent default. */
    fun strictnessRank(mode: String?): Int = when (mode?.trim()) {
        "plan" -> 0
        "default", "", null -> 1
        "acceptEdits" -> 2
        "auto" -> 3
        "bypassPermissions" -> 4
        else -> 1
    }

    /** True when [roleMode] is strictly narrower (safer) than [defaultMode]. */
    fun isStricterThanDefault(roleMode: String?, defaultMode: String?): Boolean {
        val role = roleMode?.trim()?.takeIf(String::isNotEmpty) ?: return false
        return strictnessRank(role) < strictnessRank(defaultMode)
    }

    fun modeLabel(mode: String?, res: Resources): String = when (mode?.trim()) {
        "", null, "default" -> res.getString(R.string.designsystem_perm_mode_default)
        "auto" -> res.getString(R.string.designsystem_perm_mode_auto)
        "bypassPermissions" -> res.getString(R.string.designsystem_perm_mode_bypass)
        "acceptEdits" -> res.getString(R.string.designsystem_perm_mode_accept_edits)
        "plan" -> res.getString(R.string.designsystem_perm_mode_plan)
        else -> mode.trim()
    }

    fun modeDescription(mode: String?, res: Resources): String = when (mode?.trim()) {
        "", null, "default" -> res.getString(R.string.designsystem_perm_desc_default)
        "auto" -> res.getString(R.string.designsystem_perm_desc_auto)
        "bypassPermissions" -> res.getString(R.string.designsystem_perm_desc_bypass)
        "acceptEdits" -> res.getString(R.string.designsystem_perm_desc_accept_edits)
        "plan" -> res.getString(R.string.designsystem_perm_desc_plan)
        else -> res.getString(R.string.designsystem_perm_desc_unknown, mode.trim())
    }

    fun sourceLabel(source: String?, res: Resources): String? {
        val raw = source?.trim()?.takeIf(String::isNotEmpty) ?: return null
        return when (raw) {
            "agent", "agent.new", "agent_default", "global_default" ->
                res.getString(R.string.designsystem_perm_source_agent_default)
            "role" -> res.getString(R.string.designsystem_perm_source_role)
            "task", "explicit" -> res.getString(R.string.designsystem_perm_source_task)
            "model_config", "parent" -> res.getString(R.string.designsystem_perm_source_model_config)
            "safety_boundary" -> res.getString(R.string.designsystem_perm_source_safety_boundary)
            "launcher_default", "implicit_fallback" -> res.getString(R.string.designsystem_perm_source_launcher_default)
            else -> res.getString(R.string.designsystem_perm_source_named, raw)
        }
    }

    fun blockedReasonText(
        reason: String?,
        res: Resources,
        unverifiedCause: String? = null,
        machine: String? = null,
        launcher: String? = null,
        surface: ExecutionPermissionSurface = ExecutionPermissionSurface.Plan,
    ): String? {
        val raw = reason?.trim()?.takeIf(String::isNotEmpty) ?: return null
        return when (raw) {
            "readonly" -> res.getString(R.string.designsystem_perm_reason_readonly)
            "unsupported" -> res.getString(R.string.designsystem_perm_reason_unsupported)
            "blocked_dependency" -> res.getString(R.string.designsystem_perm_reason_blocked_dependency)
            "unverified" -> unverifiedReasonText(unverifiedCause, machine, launcher, res, surface)
            else -> res.getString(R.string.designsystem_perm_reason_generic, raw)
        }
    }

    /** Plain owner-facing reason why an unverified row could not be checked, by the hub's unverified cause. */
    fun unverifiedReasonText(
        cause: String?,
        machine: String?,
        launcher: String?,
        res: Resources,
        surface: ExecutionPermissionSurface = ExecutionPermissionSurface.Plan,
    ): String {
        val machineName = machine?.trim()?.takeIf(String::isNotEmpty)
        val launcherName = launcher?.trim()?.takeIf(String::isNotEmpty)
        return when (cause?.trim()) {
            "agent_unknown" -> if (launcherName != null) {
                res.getString(R.string.designsystem_perm_reason_unverified_agent_unknown, launcherName)
            } else {
                res.getString(R.string.designsystem_perm_reason_unverified_agent_unknown_any)
            }
            "agent_settings" -> res.getString(R.string.designsystem_perm_reason_unverified_agent_settings)
            "computer_offline" -> if (machineName != null) {
                res.getString(R.string.designsystem_perm_reason_unverified_offline, machineName)
            } else {
                res.getString(R.string.designsystem_perm_reason_unverified)
            }
            "launch_failed" -> if (machineName != null) {
                res.getString(R.string.designsystem_perm_reason_unverified_launch_failed, machineName)
            } else {
                res.getString(R.string.designsystem_perm_reason_unverified)
            }
            "target_unresolved" -> res.getString(R.string.designsystem_perm_reason_unverified_target)
            "card_outdated" -> res.getString(R.string.designsystem_perm_reason_unverified_card_outdated)
            else -> when {
                surface == ExecutionPermissionSurface.Decision ->
                    res.getString(R.string.designsystem_perm_reason_unverified_refresh)
                machineName != null ->
                    res.getString(R.string.designsystem_perm_reason_unverified_machine, machineName)
                else -> res.getString(R.string.designsystem_perm_reason_unverified)
            }
        }
    }

    /** Plain owner-facing explanation for a row the owner may confirm even though it could not be verified. */
    fun unverifiedConfirmableReasonText(machine: String?, res: Resources): String {
        val machineName = machine?.trim()?.takeIf(String::isNotEmpty)
        return if (machineName != null) {
            res.getString(R.string.designsystem_perm_reason_unverified_machine, machineName)
        } else {
            res.getString(R.string.designsystem_perm_reason_unverified)
        }
    }

    /** Plain owner-facing next step when an unverified row cannot be confirmed as it stands; null when a card has none. */
    fun unverifiedNextText(
        cause: String?,
        res: Resources,
        surface: ExecutionPermissionSurface = ExecutionPermissionSurface.Plan,
    ): String? = when (cause?.trim()) {
        "agent_unknown" -> if (surface == ExecutionPermissionSurface.Decision) {
            res.getString(R.string.designsystem_perm_reason_unverified_next_agent_unknown_decision)
        } else {
            res.getString(R.string.designsystem_perm_reason_unverified_next_agent_unknown)
        }
        "agent_settings" -> res.getString(R.string.designsystem_perm_reason_unverified_next_agent_settings)
        "computer_offline" -> if (surface == ExecutionPermissionSurface.Decision) {
            res.getString(R.string.designsystem_perm_reason_unverified_next_offline_decision)
        } else {
            res.getString(R.string.designsystem_perm_reason_unverified_next_offline)
        }
        "launch_failed" -> if (surface == ExecutionPermissionSurface.Decision) {
            res.getString(R.string.designsystem_perm_reason_unverified_next_launch_failed_decision)
        } else {
            res.getString(R.string.designsystem_perm_reason_unverified_next_launch_failed)
        }
        "target_unresolved" -> if (surface == ExecutionPermissionSurface.Decision) {
            res.getString(R.string.designsystem_perm_reason_unverified_next_target_decision)
        } else {
            res.getString(R.string.designsystem_perm_reason_unverified_next_target)
        }
        "card_outdated" -> res.getString(R.string.designsystem_perm_reason_unverified_next_card_outdated)
        else -> if (surface == ExecutionPermissionSurface.Decision) {
            null
        } else {
            res.getString(R.string.designsystem_perm_reason_unverified_next_target)
        }
    }

    @Composable
    fun modeLabel(mode: String?): String = when (mode?.trim()) {
        "", null, "default" -> stringResource(R.string.designsystem_perm_mode_default)
        "auto" -> stringResource(R.string.designsystem_perm_mode_auto)
        "bypassPermissions" -> stringResource(R.string.designsystem_perm_mode_bypass)
        "acceptEdits" -> stringResource(R.string.designsystem_perm_mode_accept_edits)
        "plan" -> stringResource(R.string.designsystem_perm_mode_plan)
        else -> mode.trim()
    }

    @Composable
    fun modeDescription(mode: String?): String = when (mode?.trim()) {
        "", null, "default" -> stringResource(R.string.designsystem_perm_desc_default)
        "auto" -> stringResource(R.string.designsystem_perm_desc_auto)
        "bypassPermissions" -> stringResource(R.string.designsystem_perm_desc_bypass)
        "acceptEdits" -> stringResource(R.string.designsystem_perm_desc_accept_edits)
        "plan" -> stringResource(R.string.designsystem_perm_desc_plan)
        else -> stringResource(R.string.designsystem_perm_desc_unknown, mode.trim())
    }

    @Composable
    fun sourceLabel(source: String?): String? {
        val raw = source?.trim()?.takeIf(String::isNotEmpty) ?: return null
        return when (raw) {
            "agent", "agent.new", "agent_default", "global_default" ->
                stringResource(R.string.designsystem_perm_source_agent_default)
            "role" -> stringResource(R.string.designsystem_perm_source_role)
            "task", "explicit" -> stringResource(R.string.designsystem_perm_source_task)
            "model_config", "parent" -> stringResource(R.string.designsystem_perm_source_model_config)
            "safety_boundary" -> stringResource(R.string.designsystem_perm_source_safety_boundary)
            "launcher_default", "implicit_fallback" -> stringResource(R.string.designsystem_perm_source_launcher_default)
            else -> stringResource(R.string.designsystem_perm_source_named, raw)
        }
    }

    @Composable
    fun blockedReasonText(
        reason: String?,
        unverifiedCause: String? = null,
        machine: String? = null,
        launcher: String? = null,
        surface: ExecutionPermissionSurface = ExecutionPermissionSurface.Plan,
    ): String? {
        val raw = reason?.trim()?.takeIf(String::isNotEmpty) ?: return null
        return when (raw) {
            "readonly" -> stringResource(R.string.designsystem_perm_reason_readonly)
            "unsupported" -> stringResource(R.string.designsystem_perm_reason_unsupported)
            "blocked_dependency" -> stringResource(R.string.designsystem_perm_reason_blocked_dependency)
            "unverified" -> unverifiedReasonText(unverifiedCause, machine, launcher, surface)
            else -> stringResource(R.string.designsystem_perm_reason_generic, raw)
        }
    }

    @Composable
    fun unverifiedReasonText(
        cause: String?,
        machine: String?,
        launcher: String?,
        surface: ExecutionPermissionSurface = ExecutionPermissionSurface.Plan,
    ): String {
        val machineName = machine?.trim()?.takeIf(String::isNotEmpty)
        val launcherName = launcher?.trim()?.takeIf(String::isNotEmpty)
        return when (cause?.trim()) {
            "agent_unknown" -> if (launcherName != null) {
                stringResource(R.string.designsystem_perm_reason_unverified_agent_unknown, launcherName)
            } else {
                stringResource(R.string.designsystem_perm_reason_unverified_agent_unknown_any)
            }
            "agent_settings" -> stringResource(R.string.designsystem_perm_reason_unverified_agent_settings)
            "computer_offline" -> if (machineName != null) {
                stringResource(R.string.designsystem_perm_reason_unverified_offline, machineName)
            } else {
                stringResource(R.string.designsystem_perm_reason_unverified)
            }
            "target_unresolved" -> stringResource(R.string.designsystem_perm_reason_unverified_target)
            "card_outdated" -> stringResource(R.string.designsystem_perm_reason_unverified_card_outdated)
            else -> when {
                surface == ExecutionPermissionSurface.Decision ->
                    stringResource(R.string.designsystem_perm_reason_unverified_refresh)
                machineName != null ->
                    stringResource(R.string.designsystem_perm_reason_unverified_machine, machineName)
                else -> stringResource(R.string.designsystem_perm_reason_unverified)
            }
        }
    }

    @Composable
    fun unverifiedConfirmableReasonText(machine: String?): String {
        val machineName = machine?.trim()?.takeIf(String::isNotEmpty)
        return if (machineName != null) {
            stringResource(R.string.designsystem_perm_reason_unverified_machine, machineName)
        } else {
            stringResource(R.string.designsystem_perm_reason_unverified)
        }
    }

    @Composable
    fun unverifiedNextText(
        cause: String?,
        surface: ExecutionPermissionSurface = ExecutionPermissionSurface.Plan,
    ): String? = when (cause?.trim()) {
        "agent_unknown" -> if (surface == ExecutionPermissionSurface.Decision) {
            stringResource(R.string.designsystem_perm_reason_unverified_next_agent_unknown_decision)
        } else {
            stringResource(R.string.designsystem_perm_reason_unverified_next_agent_unknown)
        }
        "agent_settings" -> stringResource(R.string.designsystem_perm_reason_unverified_next_agent_settings)
        "computer_offline" -> if (surface == ExecutionPermissionSurface.Decision) {
            stringResource(R.string.designsystem_perm_reason_unverified_next_offline_decision)
        } else {
            stringResource(R.string.designsystem_perm_reason_unverified_next_offline)
        }
        "target_unresolved" -> if (surface == ExecutionPermissionSurface.Decision) {
            stringResource(R.string.designsystem_perm_reason_unverified_next_target_decision)
        } else {
            stringResource(R.string.designsystem_perm_reason_unverified_next_target)
        }
        "card_outdated" -> stringResource(R.string.designsystem_perm_reason_unverified_next_card_outdated)
        else -> if (surface == ExecutionPermissionSurface.Decision) {
            null
        } else {
            stringResource(R.string.designsystem_perm_reason_unverified_next_target)
        }
    }
}

/** Resolved display state for one execution permission confirmation or plan preview row. */
data class ExecutionPermissionChoice(
    val effectiveMode: String,
    val source: String?,
    val roleLabel: String?,
    val runtimeLine: String?,
    val workspace: String?,
    val allowedModes: List<String>,
    val reason: String?,
    val overrideMode: String?,
    val revision: String?,
    /** Permission mode requested by the plan row; the mode an owner confirmation starts with. */
    val requestedMode: String = "",
    /** Display name of the target computer, when known, for plain unverified explanations. */
    val machineName: String? = null,
    /** Launcher or runtime name, when known, for plain unverified explanations. */
    val launcher: String? = null,
    /** The hub's unverified cause code, rendered only through plain owner-facing copy. */
    val unverifiedCause: String? = null,
    /** True only for a non-blank revision of a row the hub explicitly marked owner_confirmable. */
    val ownerConfirmable: Boolean = false,
    /** True when the owner confirmed this row on the current preview revision. */
    val ownerConfirmed: Boolean = false,
    /** Where this row is shown, choosing the plain next-step copy that fits its surface. */
    val surface: ExecutionPermissionSurface = ExecutionPermissionSurface.Plan,
) {
    /** True only for an unverified row marked owner-confirmable that names a requested mode to start with. */
    val isOwnerConfirmableRow: Boolean
        get() = reason?.trim() == "unverified" && ownerConfirmable && requestedMode.isNotBlank()

    /** True only when an owner-confirmable row with a requested mode was confirmed by the owner. */
    val isOwnerConfirmedRow: Boolean
        get() = isOwnerConfirmableRow && ownerConfirmed

    val selectedMode: String
        get() {
            overrideMode?.takeIf(String::isNotBlank)?.let { return it }
            if (isOwnerConfirmedRow) {
                return requestedMode.takeIf(String::isNotBlank) ?: effectiveMode.ifBlank { "default" }
            }
            return effectiveMode.ifBlank { "default" }
        }

    val canFallbackToDefault: Boolean
        get() = reason == "unsupported" && allowedModes == listOf("default")

    /** A confirmed owner row is ready at its requested mode; every other blocking reason stays blocked. */
    val isBlocked: Boolean
        get() = !reason.isNullOrBlank() && !(canFallbackToDefault && overrideMode == "default") &&
            !isOwnerConfirmedRow

    val isAdjusted: Boolean
        get() {
            val override = overrideMode?.takeIf(String::isNotBlank) ?: return false
            val base = if (isOwnerConfirmedRow) {
                requestedMode.takeIf(String::isNotBlank) ?: effectiveMode.ifBlank { "default" }
            } else {
                effectiveMode
            }
            return override != base
        }

    val canAdjust: Boolean
        get() = allowedModes.distinct().size > 1
}

/**
 * Formats machine, host/engine, and agent into a single human-readable runtime line.
 */
fun formatExecutionRuntimeLine(
    machineName: String?,
    host: String?,
    agent: String?,
    launcher: String?,
): String? = listOfNotNull(
    machineName?.trim()?.takeIf(String::isNotEmpty),
    host?.trim()?.takeIf(String::isNotEmpty),
    (agent?.trim()?.takeIf(String::isNotEmpty) ?: launcher?.trim()?.takeIf(String::isNotEmpty)),
).distinct().joinToString(" \u00b7 ").ifBlank { null }

/**
 * Inline confirmation box detailing the resolved role, runtime, workspace, permission mode, source,
 * and optional one-time adjustment before an Agent starts or escalates to a writable workspace.
 */
@OptIn(ExperimentalLayoutApi::class)
@Composable
fun ExecutionPermissionBox(
    choice: ExecutionPermissionChoice,
    enabled: Boolean = true,
    onSelectMode: (String?) -> Unit,
    modifier: Modifier = Modifier,
    testTagPrefix: String = "execution-permission",
    onConfirm: (() -> Unit)? = null,
    onCancel: (() -> Unit)? = null,
) {
    val palette = PersonaTheme.palette
    val type = PersonaTheme.type
    var adjusting by remember(choice.revision, choice.effectiveMode) { mutableStateOf(false) }
    val showBorder = if (choice.isBlocked) palette.danger.dot else palette.accent
    val fill = if (choice.isBlocked) palette.sunken else palette.accentSoft
    val shape = PersonaTheme.shapes.controlShape

    Column(
        modifier = modifier.fillMaxWidth().testTag(testTagPrefix),
        verticalArrangement = Arrangement.spacedBy(Tokens.Space.xs),
    ) {
        choice.roleLabel?.takeIf(String::isNotBlank)?.let { role ->
            PermissionMetaRow(stringResource(R.string.designsystem_perm_role_label), role)
        }
        choice.runtimeLine?.takeIf(String::isNotBlank)?.let { runtime ->
            PermissionMetaRow(stringResource(R.string.designsystem_perm_runtime_label), runtime)
        }
        choice.workspace?.takeIf(String::isNotBlank)?.let { workspace ->
            PermissionMetaRow(stringResource(R.string.designsystem_perm_workspace_label), workspace)
        }

        Column(
            modifier = Modifier
                .fillMaxWidth()
                .clip(shape)
                .background(fill)
                .border(Tokens.Size.line, showBorder, shape)
                .padding(Tokens.Space.m),
            verticalArrangement = Arrangement.spacedBy(Tokens.Space.xs),
        ) {
            Row(
                modifier = Modifier.fillMaxWidth(),
                verticalAlignment = Alignment.CenterVertically,
                horizontalArrangement = Arrangement.spacedBy(Tokens.Space.s),
            ) {
                Text(
                    stringResource(R.string.designsystem_perm_tool_permission),
                    style = type.caption,
                    color = palette.ink2,
                    maxLines = 1,
                )
                Text(
                    AgentPermissionCopy.modeLabel(choice.selectedMode),
                    modifier = Modifier.weight(1f).testTag("$testTagPrefix-mode"),
                    style = type.bodyStrong,
                    color = if (choice.isBlocked) palette.danger.text else palette.ink,
                    maxLines = 1,
                    overflow = TextOverflow.Ellipsis,
                )
                if (choice.canAdjust) {
                    JButton(
                        text = stringResource(
                            if (adjusting) R.string.designsystem_perm_adjust_done
                            else R.string.designsystem_perm_adjust_once,
                        ),
                        onClick = { adjusting = !adjusting },
                        kind = JButtonKind.Quiet,
                        size = JButtonSize.Small,
                        enabled = enabled,
                        modifier = Modifier.testTag("$testTagPrefix-adjust"),
                    )
                }
            }
            Text(
                AgentPermissionCopy.modeDescription(choice.selectedMode),
                style = type.caption,
                color = palette.ink2,
            )
            val sourceText = if (choice.isAdjusted) {
                stringResource(R.string.designsystem_perm_adjusted_once)
            } else {
                AgentPermissionCopy.sourceLabel(choice.source)
            }
            sourceText?.let { src ->
                Text(
                    src,
                    modifier = Modifier.testTag("$testTagPrefix-source"),
                    style = type.caption,
                    color = palette.ink3,
                )
            }
            if (adjusting && choice.canAdjust) {
                FlowRow(
                    horizontalArrangement = Arrangement.spacedBy(Tokens.Space.xs),
                    verticalArrangement = Arrangement.spacedBy(Tokens.Space.xs),
                ) {
                    choice.allowedModes.distinct().forEach { mode ->
                        JChip(
                            text = AgentPermissionCopy.modeLabel(mode),
                            selected = choice.selectedMode == mode,
                            onClick = if (enabled) {
                                { onSelectMode(if (mode == choice.effectiveMode) null else mode) }
                            } else null,
                            modifier = Modifier.testTag("$testTagPrefix-option-$mode"),
                        )
                    }
                }
            }
            val unverified = choice.reason?.trim() == "unverified"
            val confirmable = choice.isOwnerConfirmableRow
            val confirmed = choice.isOwnerConfirmedRow
            if (confirmed) {
                Row(
                    modifier = Modifier.fillMaxWidth(),
                    verticalAlignment = Alignment.CenterVertically,
                    horizontalArrangement = Arrangement.spacedBy(Tokens.Space.s),
                ) {
                    Text(
                        stringResource(
                            R.string.designsystem_perm_confirmed,
                            AgentPermissionCopy.modeLabel(choice.requestedMode.ifBlank { choice.selectedMode }),
                        ),
                        modifier = Modifier.weight(1f).testTag("$testTagPrefix-confirmed"),
                        style = type.caption,
                        color = palette.ink2,
                    )
                    if (onCancel != null) {
                        JButton(
                            text = stringResource(R.string.designsystem_perm_confirm_undo),
                            onClick = onCancel,
                            kind = JButtonKind.Quiet,
                            size = JButtonSize.Small,
                            enabled = enabled,
                            modifier = Modifier.testTag("$testTagPrefix-confirm-undo"),
                        )
                    }
                }
            } else if (choice.isBlocked) {
                val blockedText = if (confirmable) {
                    AgentPermissionCopy.unverifiedConfirmableReasonText(choice.machineName)
                } else {
                    AgentPermissionCopy.blockedReasonText(
                        choice.reason,
                        choice.unverifiedCause,
                        choice.machineName,
                        choice.launcher,
                        choice.surface,
                    )
                }
                blockedText?.let { reason ->
                    Text(
                        reason,
                        modifier = Modifier.testTag("$testTagPrefix-blocked"),
                        style = type.caption,
                        color = palette.danger.text,
                    )
                }
                if (unverified) {
                    if (confirmable && onConfirm != null) {
                        Text(
                            stringResource(R.string.designsystem_perm_confirm_hint),
                            modifier = Modifier.testTag("$testTagPrefix-confirm-hint"),
                            style = type.caption,
                            color = palette.ink2,
                        )
                        val mode = AgentPermissionCopy.modeLabel(choice.requestedMode.ifBlank { choice.selectedMode })
                        JButton(
                            text = stringResource(R.string.designsystem_perm_confirm_action, mode),
                            onClick = onConfirm,
                            enabled = enabled,
                            kind = JButtonKind.Secondary,
                            size = JButtonSize.Small,
                            modifier = Modifier.testTag("$testTagPrefix-confirm"),
                        )
                    } else {
                        AgentPermissionCopy.unverifiedNextText(choice.unverifiedCause, choice.surface)?.let { next ->
                            Text(
                                next,
                                modifier = Modifier.testTag("$testTagPrefix-next"),
                                style = type.caption,
                                color = palette.ink3,
                            )
                        }
                    }
                }
                if (choice.canFallbackToDefault) {
                    JButton(
                        text = stringResource(R.string.designsystem_perm_use_default_once),
                        onClick = { onSelectMode("default") },
                        enabled = enabled,
                        kind = JButtonKind.Secondary,
                        size = JButtonSize.Small,
                        modifier = Modifier.testTag("$testTagPrefix-fallback-default"),
                    )
                }
            }
        }
    }
}

@Composable
private fun PermissionMetaRow(label: String, value: String) {
    Row(
        modifier = Modifier.fillMaxWidth(),
        horizontalArrangement = Arrangement.spacedBy(Tokens.Space.s),
        verticalAlignment = Alignment.Top,
    ) {
        Text(
            label,
            style = PersonaTheme.type.caption,
            color = PersonaTheme.palette.ink3,
            maxLines = 1,
        )
        Text(
            value,
            modifier = Modifier.weight(1f),
            style = PersonaTheme.type.caption,
            color = PersonaTheme.palette.ink,
            maxLines = 2,
            overflow = TextOverflow.Ellipsis,
        )
    }
}
