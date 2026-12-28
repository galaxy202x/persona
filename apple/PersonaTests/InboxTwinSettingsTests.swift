import Foundation
import Testing
@testable import Persona

@MainActor struct InboxTwinSettingsTests {
    private let initial = InboxTwinSettings(enabled: true, autoStartAgent: false, machine: "missing", writable: true)

    @Test func scopedRequestsOnlyPatchTheEditedField() async throws {
        let hub = FakeHub()
        let path = "/api/v1/settings/inbox-twin"
        let api = hub.client.showing("other")
        hub.on("GET", path, json: #"{"enabled":true,"auto_start_agent":false,"machine":"missing","writable":true,"concurrency":3}"#)
        hub.on("PUT", path) { request in
            let body = try JSONDecoder().decode([String: String].self, from: #require(request.body))
            let id = try #require(body["machine"])
            #expect(body.count == 1)
            return Data(#"{"enabled":true,"auto_start_agent":false,"machine":"\#(id)","writable":true}"#.utf8)
        }
        let model = InboxTwinSettingsModel(deps: .init(load: { try await api.inboxTwinSettings() },
                                                     save: { try await api.updateInboxTwin($0) }))
        await model.load()
        #expect(model.settings == initial)
        #expect(model.missingMachine(in: []) == "missing")
        await model.set(.machine("desktop"))
        #expect(model.settings?.machine == "desktop")
        await model.set(.machine(""))
        #expect(model.settings?.machine == "")
        #expect(model.missingMachine(in: []) == nil)
        let requests = hub.sent("GET", path) + hub.sent("PUT", path)
        #expect(requests.count == 3)
        #expect(requests.allSatisfy { $0.headers["X-Persona-Manager"] == "other" })
    }

    @Test func unsupportedAndLoadError() async {
        for status in [404, 500] {
            let model = InboxTwinSettingsModel(deps: .init(load: { throw APIError(status: status, message: "Unavailable") },
                                                         save: { _ in self.initial }))
            await model.load()
            #expect(model.unsupported == (status == 404))
            #expect((model.error != nil) == (status == 500))
            #expect(model.settings == nil)
        }
    }

    @Test func readOnlyAndDisabledAutoStart() async {
        for writable in [false, true] {
            let state = InboxTwinSettings(enabled: false, autoStartAgent: false, machine: "", writable: writable)
            let model = InboxTwinSettingsModel(deps: .init(load: { state }, save: { _ in
                Issue.record("Unexpected write")
                return state
            }))
            await model.load()
            await model.set(.autoStartAgent(true))
            if !writable {
                await model.set(.machine("other"))
                await model.set(.enabled(true))
            }
            #expect(model.settings == state)
        }
    }

    @Test func optimisticChangeAndReadOnlyResponse() async {
        weak var observed: InboxTwinSettingsModel?
        let model = InboxTwinSettingsModel(deps: .init(load: { self.initial }, save: { patch in
            #expect(patch == .enabled(false))
            #expect(observed?.settings?.enabled == false)
            #expect(observed?.saving == true)
            throw APIError(status: 503, message: "Unavailable", fields: ["code": "inbox_twin_read_only"])
        }))
        observed = model
        await model.load()
        await model.set(.enabled(false))
        #expect(model.settings?.enabled == true)
        #expect(model.settings?.writable == false)
    }

    @Test func failedSaveRollsBack() async throws {
        let model = InboxTwinSettingsModel(deps: .init(load: { self.initial }, save: { patch in
            #expect(patch == .autoStartAgent(true))
            let body = try JSONDecoder().decode([String: Bool].self, from: JSONEncoder().encode(patch))
            #expect(body == ["auto_start_agent": true])
            throw APIError(status: 500, message: "Unavailable")
        }))
        await model.load()
        await model.set(.autoStartAgent(true))
        #expect(model.settings == initial)
        #expect(model.error != nil)
        #expect(!model.saving)
    }
}
