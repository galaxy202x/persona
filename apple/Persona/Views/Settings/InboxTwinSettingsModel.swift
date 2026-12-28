import Foundation
import Observation
import PersonaWire

nonisolated struct InboxTwinSettings: Codable, Sendable, Equatable {
    var enabled: Bool
    var autoStartAgent: Bool?
    var machine: String?
    var writable: Bool?

    enum CodingKeys: String, CodingKey {
        case enabled, machine, writable
        case autoStartAgent = "auto_start_agent"
    }

    enum Patch: Encodable, Sendable, Equatable {
        case enabled(Bool), autoStartAgent(Bool), machine(String)

        func encode(to encoder: Encoder) throws {
            var fields = encoder.container(keyedBy: CodingKeys.self)
            switch self {
            case .enabled(let value): try fields.encode(value, forKey: .enabled)
            case .autoStartAgent(let value): try fields.encode(value, forKey: .autoStartAgent)
            case .machine(let value): try fields.encode(value, forKey: .machine)
            }
        }
    }
}

extension APIClient {
    func inboxTwinSettings() async throws -> InboxTwinSettings {
        try await currentAssistantSettings().getDecodedOffMain("/api/v1/settings/inbox-twin")
    }

    func updateInboxTwin(_ patch: InboxTwinSettings.Patch) async throws -> InboxTwinSettings {
        let data = try await currentAssistantSettings().request("PUT", "/api/v1/settings/inbox-twin", body: patch)
        return try await Task.detached { try JSON.decoder.decode(InboxTwinSettings.self, from: data) }.value
    }
}

@Observable final class InboxTwinSettingsModel {
    struct Deps {
        var load: () async throws -> InboxTwinSettings
        var save: (InboxTwinSettings.Patch) async throws -> InboxTwinSettings
    }

    private let deps: Deps
    private(set) var settings: InboxTwinSettings?
    private(set) var saving = false
    private(set) var unsupported = false
    private(set) var error: String?

    init(deps: Deps) { self.deps = deps }

    func missingMachine(in machines: [Machine]) -> String? {
        guard let id = settings?.machine, !id.isEmpty, !machines.contains(where: { $0.id == id }) else { return nil }
        return id
    }

    func load() async {
        guard !saving else { return }
        error = nil
        unsupported = false
        settings = nil
        do {
            settings = try await deps.load()
        } catch let failure as APIError where failure.status == 404 || failure.status == 405 {
            unsupported = true
        } catch {
            self.error = String(localized: "Couldn’t load the AI twin setting.")
        }
    }

    func set(_ patch: InboxTwinSettings.Patch) async {
        guard !saving, let before = settings, before.writable == true else { return }
        var next = before
        switch patch {
        case .enabled(let value): next.enabled = value
        case .autoStartAgent(let value):
            guard before.enabled, before.autoStartAgent != nil else { return }
            next.autoStartAgent = value
        case .machine(let value):
            guard before.machine != nil else { return }
            next.machine = value
        }
        guard next != before else { return }
        settings = next
        saving = true
        error = nil
        defer { saving = false }
        do {
            settings = try await deps.save(patch)
        } catch {
            settings = before
            if let failure = error as? APIError,
               failure.status == 404 || failure.status == 405 || failure.code == "inbox_twin_read_only" {
                settings?.writable = false
            }
            self.error = String(localized: "Couldn’t save the AI twin setting. Try again.")
        }
    }
}
