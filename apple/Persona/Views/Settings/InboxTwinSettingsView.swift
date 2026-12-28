import SwiftUI

struct InboxTwinSettingsView: View {
    @Environment(AppModel.self) private var app
    let manager: String?
    @State private var model: InboxTwinSettingsModel?

    private var scope: AssistantSettingsRequestScope {
        var scope = AssistantSettingsRequestScope(app)
        if let manager { scope.manager = manager }
        return scope
    }

    private var state: Loadable<InboxTwinSettingsModel> {
        guard let model else { return .loading }
        if model.settings != nil || model.unsupported { return .loaded(model) }
        if let error = model.error { return .failed(error) }
        return .loading
    }

    var body: some View {
        LoadableContent(state: state, retry: { Task { await load() } }) { model in
            SettingsForm {
                if let error = model.error { Section { LoadProblem(text: error) } }
                if model.unsupported {
                    Section { Text("Update your Persona server to see and change this setting.") }
                } else if let settings = model.settings {
                    controls(model, settings, machines: scope.machines(app))
                        .disabled(settings.writable != true || model.saving)
                    if settings.writable != true {
                        Section { Text("This Persona server can only show the current setting.") }
                    }
                }
            }
            .themedGroupedPage()
        }
        .detailTitle(String(localized: "Inbox AI Twin"))
        .task(id: scope) { await load() }
    }

    private func load() async {
        let api = scope.api(app)
        let next = InboxTwinSettingsModel(deps: .init(load: {
            guard let api else { throw URLError(.notConnectedToInternet) }
            return try await api.inboxTwinSettings()
        }, save: { patch in
            guard let api else { throw URLError(.notConnectedToInternet) }
            return try await api.updateInboxTwin(patch)
        }))
        model = next
        await next.load()
    }

    @ViewBuilder private func controls(_ model: InboxTwinSettingsModel, _ settings: InboxTwinSettings, machines: [Machine]) -> some View {
        Section {
            SettingsSwitchRow(title: String(localized: "AI twin"), symbol: Theme.Icon.inbox,
                              accessibilityID: "inbox-twin-enabled", isOn: Binding(get: { settings.enabled }, set: { value in
                Task { await model.set(.enabled(value)) }
            }))
        } footer: {
            Text("Draft replies to new Inbox messages. Turning this off returns unfinished drafts to Needs You.")
        }
        if let autoStart = settings.autoStartAgent {
            Section {
                SettingsSwitchRow(title: String(localized: "Auto-start Agent"), symbol: Theme.Icon.agents,
                                  accessibilityID: "inbox-twin-auto-start", isOn: Binding(get: { autoStart }, set: { value in
                    Task { await model.set(.autoStartAgent(value)) }
                })).disabled(!settings.enabled)
            } footer: {
                if settings.enabled {
                    Text("When the AI twin proposes starting an Agent, start it after the wait time unless you act first.")
                } else {
                    Text("Turn on the AI twin first.")
                }
            }
        }
        if let selected = settings.machine {
            Section("AI twin computer") {
                computerRow("", title: String(localized: "Follow assistant default"), selected: selected, model: model)
                if let missing = model.missingMachine(in: machines) {
                    computerRow(missing, title: missing, selected: selected, model: model).disabled(true)
                }
                ForEach(machines) { computer in
                    let status = computer.online ? String(localized: "Online") : String(localized: "Offline")
                    let name = computer.name.isEmpty ? computer.id : computer.name
                    computerRow(computer.id, title: "\(name) · \(status)", selected: selected, model: model)
                }
            }
        }
    }

    private func computerRow(_ id: String, title: String, selected: String, model: InboxTwinSettingsModel) -> some View {
        CheckRow(on: id == selected, title: title, id: "inbox-twin-machine.\(id)") {
            Task { await model.set(.machine(id)) }
        } content: {
            Text(verbatim: title)
        }
    }
}
