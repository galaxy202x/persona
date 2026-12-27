package persona.feature.settings

import androidx.compose.foundation.layout.*
import androidx.compose.foundation.lazy.LazyListScope
import androidx.compose.foundation.text.KeyboardOptions
import androidx.compose.material3.Text
import androidx.compose.runtime.Composable
import androidx.compose.ui.Alignment
import androidx.compose.ui.Modifier
import androidx.compose.ui.platform.testTag
import androidx.compose.ui.res.stringResource
import androidx.compose.ui.text.input.KeyboardType
import androidx.compose.ui.text.style.TextOverflow
import persona.core.contracts.GroupKeys
import persona.core.contracts.Machine
import persona.core.designsystem.*
import persona.core.designsystem.icons.PersonaIcons

// Settings › Models › Model providers › "Addresses for other computers":
// edits `remote_base_url` and `machine_base_urls` with progressive disclosure and plain-language loopback guidance.

internal fun LazyListScope.remoteBaseUrlsSection(
    state: NewProviderState,
    editable: Boolean,
    open: Boolean,
    onToggle: () -> Unit,
    onEdit: (NewProviderDraft) -> Unit,
    onPickMachine: (Int) -> Unit,
) {
    val draft = state.draft
    if (!draft.supportsRemoteBaseUrls() && state.existing?.hasRemoteBaseUrls != true) return
    if (draft.needsLoopbackRemoteHint()) {
        item("remote-urls-loopback-hint") {
            JNotice(
                text = stringResource(R.string.settings_pedit_remote_url_loopback_hint),
                modifier = Modifier.padding(top = Tokens.Space.m).testTag("loopback-base-url-hint"),
                status = Status.NeedsYou,
                icon = PersonaIcons.error,
            )
        }
    }
    item("remote-urls-toggle") {
        val configured = draft.hasConfiguredRemoteBaseUrls()
        JGroupItem(GroupPosition.Single, Modifier.padding(top = Tokens.Space.m)) {
            JRow(
                title = stringResource(R.string.settings_pedit_remote_urls_title),
                value = if (open) null else stringResource(
                    if (configured) R.string.settings_pedit_remote_urls_configured
                    else R.string.settings_pedit_remote_urls_optional,
                ),
                trailing = {
                    JIcon(
                        if (open) PersonaIcons.collapse else PersonaIcons.expand,
                        null,
                        decorative = true,
                        tint = PersonaTheme.palette.ink3,
                    )
                },
                modifier = Modifier.testTag("remote-urls-toggle"),
                onClick = onToggle,
            )
        }
    }
    if (!open) return

    val savedIds = state.savedMachineUrlIds
    val rowProblems = machineBaseUrlProblems(draft.machineBaseUrls, savedIds)
    val confirmedMachines = confirmedRemoteUrlMachines(state.machines)

    item("remote-base-url") {
        val remoteError = remoteBaseUrlProblem(draft.remoteBaseUrl)?.text()
        JTextField(
            value = draft.remoteBaseUrl,
            onValueChange = { onEdit(draft.copy(remoteBaseUrl = it)) },
            modifier = Modifier.fillMaxWidth().padding(top = Tokens.Space.m).testTag("remote-base-url-input"),
            label = stringResource(R.string.settings_pedit_remote_base_url),
            placeholder = "https://…", // i18n-ignore: URL scheme placeholder
            singleLine = true,
            enabled = editable,
            isError = remoteError != null,
            monospace = true,
            supportingText = remoteError ?: stringResource(R.string.settings_pedit_remote_base_url_hint),
            keyboardOptions = KeyboardOptions(keyboardType = KeyboardType.Uri),
        )
    }
    item("machine-base-urls-header") {
        Column(Modifier.padding(top = Tokens.Space.m), verticalArrangement = Arrangement.spacedBy(Tokens.Space.xs)) {
            Text(
                stringResource(R.string.settings_pedit_machine_base_urls),
                Modifier.padding(horizontal = rowPadding),
                style = PersonaTheme.type.labelSmall,
                color = PersonaTheme.palette.ink2,
                maxLines = 1,
                overflow = TextOverflow.Ellipsis,
            )
            SettingsCaption(
                stringResource(R.string.settings_pedit_machine_base_urls_hint),
                Modifier.padding(horizontal = rowPadding),
            )
        }
    }
    draft.machineBaseUrls.forEachIndexed { index, row ->
        val problem = rowProblems.getOrElse(index) { MachineBaseUrlRowProblem() }
        item("machine-base-url-$index") {
            MachineBaseUrlRowCard(
                index = index,
                row = row,
                problem = problem,
                machines = state.machines,
                savedIds = savedIds,
                editable = editable,
                onPickMachine = { onPickMachine(index) },
                onUrlChange = { url ->
                    val updated = draft.machineBaseUrls.mapIndexed { i, item -> if (i == index) item.copy(url = url) else item }
                    onEdit(draft.copy(machineBaseUrls = updated))
                },
                onRemove = {
                    val updated = draft.machineBaseUrls.filterIndexed { i, _ -> i != index }
                    onEdit(draft.copy(machineBaseUrls = updated))
                },
            )
        }
    }
    item("machine-base-urls-add") {
        if (confirmedMachines.isNotEmpty()) {
            Box(Modifier.padding(top = Tokens.Space.s)) {
                JButton(
                    text = stringResource(R.string.settings_pedit_machine_url_add),
                    onClick = {
                        val nextId = nextRemoteUrlMachineId(draft.machineBaseUrls, confirmedMachines)
                        onEdit(draft.copy(machineBaseUrls = draft.machineBaseUrls + MachineBaseUrlRow(machineId = nextId)))
                    },
                    modifier = Modifier.testTag("machine-base-url-add"),
                    kind = JButtonKind.Secondary,
                    size = JButtonSize.Small,
                    icon = PersonaIcons.add,
                    enabled = editable,
                )
            }
        } else {
            SettingsCaption(
                stringResource(R.string.settings_pedit_machine_url_no_computers),
                Modifier.padding(horizontal = rowPadding, vertical = Tokens.Space.s),
            )
        }
    }
}

@Composable
private fun machineRemoteUrlDisplayLabel(machine: Machine): String {
    val base = machine.displayName.ifBlank { GroupKeys.raw(machine.id) }
    return if (machine.online) base else stringResource(R.string.settings_pedit_machine_url_offline, base)
}

@Composable
private fun selectedMachineLabel(machineId: String, machines: List<Machine>): String {
    val id = machineId.trim()
    if (id.isEmpty()) return stringResource(R.string.settings_pedit_machine_url_select)
    val match = machines.firstOrNull { GroupKeys.namespaceOf(it.id) == null && GroupKeys.raw(it.id) == id }
    return if (match != null) machineRemoteUrlDisplayLabel(match)
    else stringResource(R.string.settings_pedit_machine_url_unknown, id)
}

@Composable
private fun MachineBaseUrlRowCard(
    index: Int,
    row: MachineBaseUrlRow,
    problem: MachineBaseUrlRowProblem,
    machines: List<Machine>,
    savedIds: Set<String>,
    editable: Boolean,
    onPickMachine: () -> Unit,
    onUrlChange: (String) -> Unit,
    onRemove: () -> Unit,
) {
    val id = row.machineId.trim()
    val machineError = problem.machine?.text()
    val urlError = problem.url?.text()
    val showUrlError = urlError != null && (row.url.isNotEmpty() || id.isEmpty())
    val clearedSaved = urlError == null && machineError == null && id.isNotEmpty() && row.url.isBlank() && id in savedIds
    val supportingText = when {
        showUrlError -> urlError
        clearedSaved -> stringResource(R.string.settings_pedit_machine_url_cleared)
        urlError != null -> urlError
        else -> null
    }
    JCard(
        modifier = Modifier.padding(top = Tokens.Space.s).testTag("machine-base-url-row-$index"),
        padding = Tokens.Space.m,
    ) {
        Row(
            modifier = Modifier.fillMaxWidth(),
            verticalAlignment = Alignment.CenterVertically,
            horizontalArrangement = Arrangement.spacedBy(Tokens.Space.xs),
        ) {
            JRow(
                title = stringResource(R.string.settings_pedit_machine_url_computer),
                value = selectedMachineLabel(row.machineId, machines),
                modifier = Modifier.weight(1f).testTag("machine-base-url-picker-$index"),
                enabled = editable,
                chevron = true,
                onClick = onPickMachine,
            )
            JIconButton(
                icon = PersonaIcons.close,
                contentDescription = stringResource(R.string.settings_pedit_machine_url_remove),
                onClick = onRemove,
                modifier = Modifier.testTag("machine-base-url-remove-$index"),
                enabled = editable,
            )
        }
        Spacer(Modifier.height(Tokens.Space.s))
        JTextField(
            value = row.url,
            onValueChange = onUrlChange,
            modifier = Modifier.fillMaxWidth().testTag("machine-base-url-input-$index"),
            label = stringResource(R.string.settings_pedit_machine_url_address),
            placeholder = "https://…", // i18n-ignore: URL scheme placeholder
            singleLine = true,
            enabled = editable,
            isError = showUrlError,
            monospace = true,
            supportingText = supportingText,
            keyboardOptions = KeyboardOptions(keyboardType = KeyboardType.Uri),
        )
        if (machineError != null) {
            JInlineStatus(machineError, Modifier.padding(top = Tokens.Space.xs), tone = InlineTone.Failed)
        }
    }
}

@Composable
internal fun MachineBaseUrlPickerSheet(
    row: MachineBaseUrlRow,
    machines: List<Machine>,
    onPick: (String) -> Unit,
    onDismiss: () -> Unit,
) {
    val id = row.machineId.trim()
    val ownHubMachines = machines.filter { GroupKeys.namespaceOf(it.id) == null }.distinctBy { GroupKeys.raw(it.id) }
    val confirmed = confirmedRemoteUrlMachines(machines)
    val knownIds = ownHubMachines.mapTo(HashSet()) { GroupKeys.raw(it.id) }
    val isUnknown = id.isNotEmpty() && id !in knownIds
    val pendingSelected = ownHubMachines.filter { it.pending && GroupKeys.raw(it.id) == id }
    val options = confirmed + pendingSelected

    val actions = buildList {
        add(JAction(stringResource(R.string.settings_pedit_machine_url_select), checked = id.isEmpty(), onClick = { onPick("") }))
        if (isUnknown) {
            add(JAction(stringResource(R.string.settings_pedit_machine_url_unknown, id), PersonaIcons.laptop, checked = true, onClick = { onPick(row.machineId) }))
        }
        options.forEach { m ->
            val rawId = GroupKeys.raw(m.id)
            add(JAction(machineRemoteUrlDisplayLabel(m), PersonaIcons.laptop, checked = rawId == id, onClick = { onPick(rawId) }))
        }
    }
    JActionSheet(
        actions = actions,
        onDismiss = onDismiss,
        title = stringResource(R.string.settings_pedit_machine_url_computer),
    )
}
