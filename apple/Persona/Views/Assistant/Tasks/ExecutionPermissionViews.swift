import PersonaWire
import SwiftUI

/// Shared plain-language permission mode labels, explanations, source text, and comparison helpers
/// matching the server and Web (`web/src/lib/agent-permission-copy.ts`, `ExecutionPermission.tsx`).
nonisolated enum AgentPermissionCopy {
    static let commonModes = ["default", "auto", "bypassPermissions"]
    static let configurableModes = ["default", "auto", "bypassPermissions", "acceptEdits"]

    private static let modeReach: [String: Int] = [
        "plan": 0,
        "default": 1,
        "acceptEdits": 2,
        "auto": 3,
        "bypassPermissions": 4,
    ]

    static func isStricter(_ mode: String, than defaultMode: String?) -> Bool {
        guard let a = modeReach[mode], let defaultMode, let b = modeReach[defaultMode] else { return false }
        return a < b
    }

    static func modeTitle(_ mode: String) -> String {
        switch mode {
        case "default": String(localized: "Ask per request [Agent Permissions]")
        case "auto": String(localized: "Auto [Plan Card Permission]")
        case "bypassPermissions": String(localized: "Full access [Agent Permissions]")
        case "acceptEdits": String(localized: "Auto-Edit")
        case "plan": String(localized: "Plan Only")
        default: SessionModes.listedOption(mode).title
        }
    }

    static func modeDetail(_ mode: String) -> String {
        switch mode {
        case "default": String(localized: "The agent uses its own rules to decide when to ask for approval. [Agent Permissions]")
        case "auto": String(localized: "Use the agent’s built-in automatic review. [Agent Permissions]")
        case "bypassPermissions": String(localized: "Use the agent’s built-in full access mode. [Agent Permissions]")
        case "acceptEdits": String(localized: "Use the agent’s built-in mode for accepting edits. [Agent Permissions]")
        default: ""
        }
    }

    static func sourceText(_ source: String) -> String {
        switch source {
        case "agent": String(localized: "From “Agent default permission” [Agent Permissions]")
        case "role": String(localized: "From “Dispatch role permissions” [Agent Permissions]")
        case "global": String(localized: "From “Persona default permission” [Agent Permissions]")
        case "device": String(localized: "Set by the computer running the task [Agent Permissions]")
        case "launcher": String(localized: "Set by the execution environment [Agent Permissions]")
        case "legacy": String(localized: "Previously approved for this task [Agent Permissions]")
        case "space": String(localized: "From space settings [Agent Permissions]")
        case "explicit": String(localized: "Set when the task was assigned [Agent Permissions]")
        case "once": String(localized: "For this task only [Agent Permissions]")
        default: ""
        }
    }

    /// Why the option can't be chosen and what the owner can do, in the plan card's words (TaskViews) where the cause is
    /// the same. A server from before unverified_cause sends none, and a newer one may send a cause this app does not
    /// know: the generic sentence.
    static func restriction(_ offer: TodoExecutionPermission, machine: String) -> (why: String, next: String?) {
        switch (offer.reason, offer.unverifiedCause) {
        case ("unsupported", _):
            return (String(localized: "This computer does not support the requested permissions. [Agent Permissions]"), nil)
        case ("readonly", _):
            return (String(localized: "This environment is read-only. Choose one that allows edits. [Agent Permissions]"), nil)
        case (_, .agentUnknown?):
            let launcher = offer.launcher ?? ""
            return (launcher.isEmpty
                    ? String(localized: "Persona can’t tell which Agent this task’s launcher runs, so it can’t check this permission for you. [Agent Permissions]")
                    : String(localized: "Persona can’t tell which Agent the launcher “\(launcher)” runs, so it can’t check this permission for you. [Agent Permissions]"),
                    String(localized: "To go on: have Persona close this read-only task and start a new one, and confirm the permission yourself on its Start card. Or switch to a launcher it recognizes, such as Claude Code. [Agent Permissions]"))
        case (_, .agentSettings?):
            return (String(localized: "This Agent’s own settings decide its permission, so Persona can’t allow it here. [Agent Permissions]"),
                    String(localized: "To go on: have Persona close this read-only task and start a new one. [Agent Permissions]"))
        case (_, .computerOffline?):
            return (String(localized: "\(machine) isn’t connected right now. [Agent Permissions]"),
                    String(localized: "Choose this once the computer is back. To use another one, have Persona start a new task. [Agent Permissions]"))
        case (_, .launchFailed?):
            return (String(localized: "Couldn’t verify this task’s launch settings on \(machine). [Agent Permissions]"),
                    String(localized: "To go on: check the computer’s launch settings or have Persona start a new task with another model or computer. [Agent Permissions]"))
        case (_, .targetUnresolved?):
            return (String(localized: "Persona couldn’t settle ahead of time the computer, folder or launcher this task needs. [Agent Permissions]"),
                    String(localized: "To go on: have Persona close this read-only task and start a new one that names the computer and folder. [Agent Permissions]"))
        case (_, .cardOutdated?):
            return (String(localized: "This card no longer matches the task’s current conversation or folder. [Agent Permissions]"),
                    String(localized: "If it still says this after a refresh, ask Persona for a new card. [Agent Permissions]"))
        case (_, .unknown?), (_, nil):
            return (String(localized: "Couldn’t verify permissions. Refresh and try again. [Agent Permissions]"), nil)
        }
    }

    static func agentDisplayName(_ raw: String) -> String {
        switch raw.lowercased() {
        case "claude": "Claude Code"
        case "codex": "Codex"
        case "agy": "Antigravity"
        case "cursor": "Cursor"
        case "opencode": "OpenCode"
        case "pi": "Pi"
        case "grok": "Grok"
        case "omp": "OMP"
        case "traex": "TraeX"
        default: raw
        }
    }
}

/// Resolved execution-permission choice state for one decision option.
nonisolated struct ExecutionPermissionChoice: Equatable, Sendable {
    var offer: TodoExecutionPermission
    var mode: String
    var modes: [String]
    var fallback: Bool
    var blocked: Bool

    init(offer: TodoExecutionPermission, selectedMode: String?) {
        let supported = offer.allowedModes.filter { AgentPermissionCopy.configurableModes.contains($0) }
        let isFallback = offer.reason == "unsupported" && supported == ["default"]
        let resolvedMode = selectedMode ?? (isFallback ? "" : offer.mode)
        self.offer = offer
        self.modes = supported
        self.fallback = isFallback
        self.mode = resolvedMode
        self.blocked = !supported.contains(resolvedMode) || (offer.reason != nil && !isFallback)
    }

    var source: String {
        !fallback && mode == offer.mode ? offer.source : "once"
    }
}

/// Inline confirmation box showing the resolved target, role, workspace, permission mode, and optional
/// one-time adjustment for a decision option that starts writable Agent work.
struct ExecutionPermissionBox: View {
    var choice: ExecutionPermissionChoice
    var optionLabel: String? = nil
    var leadsTo: String? = nil
    var disabled = false
    var onSelectMode: (String) -> Void
    @State private var editing = false

    private var machineDisplay: String {
        let id = choice.offer.machine ?? ""
        guard !id.isEmpty else { return "" }
        let model = AppModel.shared
        return model.machine(model.hubRef(id))?.name ?? id
    }

    private var targetLine: String {
        var parts: [String] = []
        let machineName = machineDisplay
        if !machineName.isEmpty { parts.append(machineName) }
        if let host = choice.offer.host, !host.isEmpty {
            let model = AppModel.shared
            let machine = choice.offer.machine.flatMap { model.machine(model.hubRef($0)) }
            let runtime = host == "agy" ? AgentPermissionCopy.agentDisplayName("agy") : (machine?.engineName(host) ?? host)
            if !runtime.isEmpty { parts.append(runtime) }
        }
        if let agent = choice.offer.agent, !agent.isEmpty {
            parts.append(AgentPermissionCopy.agentDisplayName(agent))
        }
        return parts.joined(separator: " · ")
    }

    var body: some View {
        let offer = choice.offer
        let target = targetLine
        let sourceText = AgentPermissionCopy.sourceText(choice.source)
        VStack(alignment: .leading, spacing: Theme.Space.xs) {
            if let optionLabel, !optionLabel.isEmpty {
                Text(optionLabel)
                    .font(Theme.Font.captionStrong)
                    .foregroundStyle(.primary)
            }
            if let leadsTo, !leadsTo.isEmpty {
                Text(leadsTo)
                    .font(Theme.Font.caption)
                    .foregroundStyle(.primary)
                    .fixedSize(horizontal: false, vertical: true)
            }
            if (offer.roleLabel?.isEmpty == false) || !target.isEmpty || (offer.workspace?.isEmpty == false) {
                VStack(alignment: .leading, spacing: Theme.Space.xxs) {
                    if let role = offer.roleLabel, !role.isEmpty {
                        contextRow(String(localized: "Next role [Agent Permissions]"), value: role, monospaced: false)
                    }
                    if !target.isEmpty {
                        contextRow(String(localized: "Runs on [Agent Permissions]"), value: target, monospaced: false)
                    }
                    if let workspace = offer.workspace, !workspace.isEmpty {
                        contextRow(String(localized: "Workspace [Agent Permissions]"), value: workspace, monospaced: true)
                    }
                }
            }
            VStack(alignment: .leading, spacing: Theme.Space.xs) {
                HStack(spacing: Theme.Space.s) {
                    Text("Tool permissions [Agent Permissions]")
                        .font(Theme.Font.label)
                        .foregroundStyle(.secondary)
                    if !choice.blocked {
                        Text(AgentPermissionCopy.modeTitle(choice.mode))
                            .font(Theme.Font.captionStrong)
                            .foregroundStyle(.primary)
                    }
                    Spacer(minLength: 0)
                    if !choice.blocked, choice.modes.count > 1 {
                        Button {
                            withAnimation(Theme.Motion.state) { editing.toggle() }
                        } label: {
                            Text(editing ? String(localized: "Close [Agent Permissions]") : String(localized: "Change for this task [Agent Permissions]"))
                                .font(Theme.Font.label)
                                .foregroundStyle(Theme.accent)
                                .lineLimit(1)
                        }
                        .buttonStyle(.plain)
                        .disabled(disabled)
                        .accessibilityIdentifier("execution-permission.adjust")
                    }
                }
                if editing, !choice.blocked, choice.modes.count > 1 {
                    FlowLayoutRow(spacing: Theme.Space.xs) {
                        ForEach(choice.modes, id: \.self) { value in
                            let selected = value == choice.mode
                            Button {
                                Haptics.tap()
                                onSelectMode(value)
                            } label: {
                                Text(AgentPermissionCopy.modeTitle(value))
                                    .font(Theme.Font.label)
                                    .lineLimit(1)
                            }
                            .themedButton(prominent: selected)
                            .disabled(disabled)
                            .accessibilityAddTraits(selected ? .isSelected : [])
                            .accessibilityIdentifier("execution-permission.mode.\(value)")
                        }
                    }
                }
                if choice.blocked {
                    let restriction = AgentPermissionCopy.restriction(offer, machine: machineDisplay)
                    Text(restriction.why)
                        .font(Theme.Font.label)
                        .foregroundStyle(Theme.cautionText)
                        .fixedSize(horizontal: false, vertical: true)
                        .accessibilityIdentifier("execution-permission.blocked")
                    if let next = restriction.next {
                        Text(next)
                            .font(Theme.Font.label)
                            .foregroundStyle(.secondary)
                            .fixedSize(horizontal: false, vertical: true)
                    }
                    if choice.fallback {
                        let fallbackLabel = AgentPermissionCopy.modeTitle("default")
                        Button {
                            Haptics.tap()
                            onSelectMode("default")
                        } label: {
                            Text("Use “\(fallbackLabel)” for this task [Agent Permissions]")
                                .font(Theme.Font.captionStrong)
                                .lineLimit(1)
                        }
                        .themedButton()
                        .disabled(disabled)
                        .accessibilityIdentifier("execution-permission.fallback")
                    }
                } else {
                    let detail = AgentPermissionCopy.modeDetail(choice.mode)
                    if !detail.isEmpty {
                        Text(detail)
                            .font(Theme.Font.label)
                            .foregroundStyle(.secondary)
                            .fixedSize(horizontal: false, vertical: true)
                    }
                    if !sourceText.isEmpty {
                        Text(sourceText)
                            .font(Theme.Font.label)
                            .foregroundStyle(.secondary)
                            .fixedSize(horizontal: false, vertical: true)
                    }
                }
            }
            .padding(Theme.Space.s)
            .frame(maxWidth: .infinity, alignment: .leading)
            .background(choice.blocked ? Theme.caution.opacity(0.12) : Theme.accent.opacity(0.08),
                        in: .rect(cornerRadius: Theme.Radius.control, style: .continuous))
            .overlay {
                RoundedRectangle(cornerRadius: Theme.Radius.control, style: .continuous)
                    .strokeBorder(choice.blocked ? Theme.caution.opacity(0.35) : Theme.accent.opacity(0.22), lineWidth: Theme.Size.hairline)
            }
        }
        .accessibilityElement(children: .contain)
        .accessibilityIdentifier("execution-permission.box")
    }

    private func contextRow(_ label: String, value: String, monospaced: Bool) -> some View {
        HStack(alignment: .firstTextBaseline, spacing: Theme.Space.s) {
            Text(label)
                .font(Theme.Font.label)
                .foregroundStyle(.secondary)
            Text(value)
                .font(monospaced ? Theme.Font.code : Theme.Font.label)
                .foregroundStyle(.primary)
                .lineLimit(2)
                .fixedSize(horizontal: false, vertical: true)
        }
    }
}
