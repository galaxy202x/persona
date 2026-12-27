import Foundation
import SwiftUI
import Testing
import UIKit
@testable import Persona
import PersonaWire

/// Unified four-tier global permission policy tests for Apple (#42721):
/// protocol decoding/encoding, normalization, 3-tier / intermediate 4-tier / current 4-tier / legacy fallback,
/// unpersisted explicit apply, Full access second-step owner confirmation, echo verification,
/// approval_plain_explain orthogonal switch, Agent Follow-Up / Park Watch convergence, and Cursor launcher authority.
@MainActor struct UnifiedPermissionTierTests {
    // MARK: - Normalization & Selectable Tiers

    @Test func normalizeMapsCanonicalAndLegacyValuesFailClosed() {
        #expect(UnifiedPermissionTier.normalize("default") == .default)
        #expect(UnifiedPermissionTier.normalize("acceptEdits") == .acceptEdits)
        #expect(UnifiedPermissionTier.normalize("acceptedits") == .acceptEdits)
        #expect(UnifiedPermissionTier.normalize("auto") == .auto)
        #expect(UnifiedPermissionTier.normalize("bypassPermissions") == .bypassPermissions)
        #expect(UnifiedPermissionTier.normalize("bypass") == .bypassPermissions)
        #expect(UnifiedPermissionTier.normalize("danger") == .bypassPermissions)
        #expect(UnifiedPermissionTier.normalize("full") == .bypassPermissions)
        #expect(UnifiedPermissionTier.normalize("autonomous") == .bypassPermissions)
        // Legacy & unknown values fail closed to default without silent escalation.
        #expect(UnifiedPermissionTier.normalize("plan") == .default)
        #expect(UnifiedPermissionTier.normalize("guided") == .default)
        #expect(UnifiedPermissionTier.normalize("model_led") == .default)
        #expect(UnifiedPermissionTier.normalize("") == .default)
        #expect(UnifiedPermissionTier.normalize(nil) == .default)
        #expect(UnifiedPermissionTier.normalize("unknown_future_tier") == .default)
    }

    @Test func selectableTiersFollowManagerCapabilityRules() {
        // 1. Current 4-tier manager advertises permission_tiers explicitly.
        let advertised = UnifiedPermissionTier.selectable(
            advertised: ["bypassPermissions", "default", "acceptEdits", "auto", "unknown_future"],
            currentTier: .default,
            hasExplicitField: true
        )
        #expect(advertised == [.default, .acceptEdits, .auto, .bypassPermissions])

        // Advertised 3-tier subset filters cleanly.
        let advertisedThree = UnifiedPermissionTier.selectable(
            advertised: ["default", "auto", "bypassPermissions"],
            currentTier: .auto,
            hasExplicitField: true
        )
        #expect(advertisedThree == [.default, .auto, .bypassPermissions])

        // 2. Intermediate 4-tier manager emits permission_tier_explicit without permission_tiers.
        let intermediate = UnifiedPermissionTier.selectable(
            advertised: nil,
            currentTier: .default,
            hasExplicitField: true
        )
        #expect(intermediate == [.default, .acceptEdits, .auto, .bypassPermissions])

        // 3. Older 3-tier manager emits neither permission_tiers nor permission_tier_explicit:
        // hide acceptEdits unless current tier is already acceptEdits.
        let legacyThree = UnifiedPermissionTier.selectable(
            advertised: nil,
            currentTier: .auto,
            hasExplicitField: false
        )
        #expect(legacyThree == [.default, .auto, .bypassPermissions])

        let alreadyAcceptEdits = UnifiedPermissionTier.selectable(
            advertised: nil,
            currentTier: .acceptEdits,
            hasExplicitField: false
        )
        #expect(alreadyAcceptEdits == [.default, .acceptEdits, .auto, .bypassPermissions])
    }

    // MARK: - Protocol Decoding & Encoding

    @Test func assistantStateAndModelConfigurationDecodeOptionalTierFieldsWithLegacyFallback() throws {
        // Legacy manager omits all unified tier fields.
        let legacyAssistant = try JSON.decoder.decode(
            APIClient.AssistantState.self,
            from: Data(#"{"machine_id":"m1","launcher":"claude","cwd":"/a","conversations":[],"manager":"assistant","default_permission_mode":"auto"}"#.utf8)
        )
        #expect(legacyAssistant.permissionTier == nil)
        #expect(legacyAssistant.permissionTierExplicit == nil)
        #expect(legacyAssistant.permissionTiers == nil)
        #expect(legacyAssistant.approvalPlainExplain == nil)

        // Current 4-tier manager emits all unified fields.
        let currentAssistant = try JSON.decoder.decode(
            APIClient.AssistantState.self,
            from: Data(#"""
            {"machine_id":"m1","launcher":"claude","cwd":"/a","conversations":[],"manager":"assistant",
             "permission_tier":"acceptEdits","permission_tier_explicit":true,
             "permission_tiers":["default","acceptEdits","auto","bypassPermissions"],
             "approval_plain_explain":true,"auto_approve_reversible_settings":false}
            """#.utf8)
        )
        #expect(currentAssistant.permissionTier == "acceptEdits")
        #expect(currentAssistant.permissionTierExplicit == true)
        #expect(currentAssistant.permissionTiers == ["default", "acceptEdits", "auto", "bypassPermissions"])
        #expect(currentAssistant.approvalPlainExplain == true)
        #expect(currentAssistant.autoApproveReversibleSettings == false)

        // ModelConfiguration decodes optional permission_tier cleanly when present or absent.
        let legacyMC = try JSON.decoder.decode(
            ModelConfiguration.self,
            from: Data(#"{"purposes":[],"providers":[],"default_permission_mode":"default"}"#.utf8)
        )
        #expect(legacyMC.permissionTier == nil)

        let unifiedMC = try JSON.decoder.decode(
            ModelConfiguration.self,
            from: Data(#"{"purposes":[],"providers":[],"default_permission_mode":"auto","permission_tier":"auto"}"#.utf8)
        )
        #expect(unifiedMC.permissionTier == "auto")
    }

    @Test func assistantConfigBodyEncodesSparsePermissionTierAndConfirmAutonomous() throws {
        var ordinary = APIClient.AssistantConfigBody()
        ordinary.permissionTier = "acceptEdits"
        let ordinaryObj = try #require(JSONSerialization.jsonObject(with: JSONEncoder().encode(ordinary)) as? [String: Any])
        #expect(ordinaryObj.count == 1)
        #expect(ordinaryObj["permission_tier"] as? String == "acceptEdits")
        #expect(ordinaryObj["confirm_autonomous"] == nil)

        var full = APIClient.AssistantConfigBody()
        full.permissionTier = "bypassPermissions"
        full.confirmAutonomous = true
        let fullObj = try #require(JSONSerialization.jsonObject(with: JSONEncoder().encode(full)) as? [String: Any])
        #expect(fullObj.count == 2)
        #expect(fullObj["permission_tier"] as? String == "bypassPermissions")
        #expect(fullObj["confirm_autonomous"] as? Bool == true)
    }

    // MARK: - AgentPermissionsModel Unified Four-Tier Flow

    @Test func unifiedTierSavesDirectlyForSafeTiersAndRequiresConfirmationForFullAccess() async throws {
        let hub = FakeHub()
        var currentTier = "default"
        var persisted = true
        var plainExplain = false
        var writes: [[String: Any]] = []

        hub.on("GET", "/api/v1/assistant") { _ in
            Data(#"""
            {"machine_id":"m1","launcher":"claude","cwd":"/a","conversations":[],"manager":"assistant",
             "permission_tier":"\#(currentTier)","permission_tier_explicit":\#(persisted),
             "permission_tiers":["default","acceptEdits","auto","bypassPermissions"],
             "default_permission_mode":"\#(currentTier)",
             "agent_card_supervision":"main_only",
             "approval_plain_explain":\#(plainExplain)}
            """#.utf8)
        }
        hub.on("PUT", "/api/v1/assistant") { req in
            let body = (try? JSONSerialization.jsonObject(with: req.body ?? Data()) as? [String: Any]) ?? [:]
            writes.append(body)
            if let next = body["permission_tier"] as? String {
                if next == "bypassPermissions" && body["confirm_autonomous"] as? Bool != true {
                    throw APIError(status: 400, message: "confirmation required", fields: ["code": "full_access_confirmation_required"])
                }
                currentTier = next
                persisted = true
            }
            if let explain = body["approval_plain_explain"] as? Bool {
                plainExplain = explain
            }
            return Data(#"""
            {"machine_id":"m1","launcher":"claude","cwd":"/a","conversations":[],"manager":"assistant",
             "permission_tier":"\#(currentTier)","permission_tier_explicit":\#(persisted),
             "permission_tiers":["default","acceptEdits","auto","bypassPermissions"],
             "default_permission_mode":"\#(currentTier)",
             "agent_card_supervision":"main_only",
             "approval_plain_explain":\#(plainExplain)}
            """#.utf8)
        }
        hub.on("GET", "/api/v1/model-config") { _ in
            Data(#"""
            {"purposes":[],"providers":[{"id":"launcher.claude","name":"Claude","kind":"launcher","agent":"claude"}],
             "permission_tier":"\#(currentTier)","default_permission_mode":"\#(currentTier)"}
            """#.utf8)
        }

        var savedStates: [APIClient.AssistantState] = []
        var toasts: [Toast] = []
        let model = AgentPermissionsModel(deps: .init(
            api: { hub.client },
            hubFeatures: { [AgentPermissionsModel.modelRolesFeature] },
            heldAssistant: { nil },
            savedAssistant: { savedStates.append($0) },
            toast: { toasts.append($0) }
        ))
        await model.load()

        #expect(model.unifiedTierSupported)
        #expect(model.unifiedTierExplicit)
        #expect(model.unifiedTier == .default)
        #expect(model.unifiedTiers == [.default, .acceptEdits, .auto, .bypassPermissions])
        #expect(model.approvalRoutingScope == "main_only")
        #expect(model.approvalPlainExplain == false)

        // Switching to acceptEdits saves immediately without confirmation.
        await model.chooseUnifiedTier(.acceptEdits)
        #expect(!model.fullAccessConfirmShown)
        #expect(model.unifiedTier == .acceptEdits)
        #expect(writes.last?["permission_tier"] as? String == "acceptEdits")
        #expect(writes.last?["confirm_autonomous"] == nil)

        // Switching to auto saves immediately without confirmation.
        await model.chooseUnifiedTier(.auto)
        #expect(!model.fullAccessConfirmShown)
        #expect(model.unifiedTier == .auto)
        #expect(writes.last?["permission_tier"] as? String == "auto")

        // Choosing Full access opens confirmation without writing yet.
        let countBeforeFull = writes.count
        await model.chooseUnifiedTier(.bypassPermissions)
        #expect(model.fullAccessConfirmShown)
        let confirmation = try #require(model.fullAccessConfirmation)
        #expect(writes.count == countBeforeFull)

        // Cancelling sends nothing.
        model.cancelFullAccess()
        #expect(!model.fullAccessConfirmShown)
        #expect(model.fullAccessConfirmation == nil)
        #expect(writes.count == countBeforeFull)

        // Re-choosing and confirming sends confirm_autonomous: true.
        await model.chooseUnifiedTier(.bypassPermissions)
        let secondConfirmation = try #require(model.fullAccessConfirmation)
        #expect(secondConfirmation != confirmation)
        await model.confirmFullAccess(secondConfirmation)
        #expect(!model.fullAccessConfirmShown)
        #expect(model.unifiedTier == .bypassPermissions)
        #expect(writes.last?["permission_tier"] as? String == "bypassPermissions")
        #expect(writes.last?["confirm_autonomous"] as? Bool == true)
        #expect(savedStates.last?.permissionTier == "bypassPermissions")

        // Stepping back down to default saves without confirmation.
        await model.chooseUnifiedTier(.default)
        #expect(model.unifiedTier == .default)
        #expect(writes.last?["permission_tier"] as? String == "default")
        #expect(writes.last?["confirm_autonomous"] == nil)

        // Orthogonal approval_plain_explain switch saves cleanly.
        await model.saveApprovalPlainExplain(true)
        #expect(model.approvalPlainExplain == true)
        #expect(writes.last?["approval_plain_explain"] as? Bool == true)
        #expect(toasts.allSatisfy { $0.style != .error })
    }

    @Test func unpersistedFreshInstallAllowsExplicitlyApplyingPreselectedDefault() async throws {
        let hub = FakeHub()
        var persisted = false
        var currentTier = "default"
        var writes: [[String: Any]] = []

        hub.on("GET", "/api/v1/assistant") { _ in
            Data(#"""
            {"machine_id":"m1","launcher":"claude","cwd":"/a","conversations":[],"manager":"assistant",
             "permission_tier":"\#(currentTier)","permission_tier_explicit":\#(persisted),
             "permission_tiers":["default","acceptEdits","auto","bypassPermissions"]}
            """#.utf8)
        }
        hub.on("PUT", "/api/v1/assistant") { req in
            let body = (try? JSONSerialization.jsonObject(with: req.body ?? Data()) as? [String: Any]) ?? [:]
            writes.append(body)
            if let next = body["permission_tier"] as? String {
                currentTier = next
                persisted = true
            }
            return Data(#"""
            {"machine_id":"m1","launcher":"claude","cwd":"/a","conversations":[],"manager":"assistant",
             "permission_tier":"\#(currentTier)","permission_tier_explicit":true,
             "permission_tiers":["default","acceptEdits","auto","bypassPermissions"]}
            """#.utf8)
        }
        hub.on("GET", "/api/v1/model-config") { _ in
            let tierField = persisted ? #""permission_tier":"\#(currentTier)","# : ""
            return Data(#"{"purposes":[],"providers":[],\#(tierField)"default_permission_mode":""}"#.utf8)
        }

        let model = AgentPermissionsModel(deps: .init(
            api: { hub.client },
            hubFeatures: { [] },
            heldAssistant: { nil },
            savedAssistant: { _ in },
            toast: { _ in }
        ))
        await model.load()

        #expect(model.unifiedTierSupported)
        #expect(!model.unifiedTierExplicit)
        #expect(model.unifiedTier == .default)

        // Choosing the pre-highlighted default tier writes it explicitly because it wasn't persisted yet.
        await model.chooseUnifiedTier(.default)
        #expect(writes.count == 1)
        #expect(writes.first?["permission_tier"] as? String == "default")
        #expect(model.unifiedTierExplicit)

        // Once explicitly persisted, tapping the same tier again is a no-op.
        await model.chooseUnifiedTier(.default)
        #expect(writes.count == 1)
    }

    @Test func olderThreeTierManagerHidesAcceptEditsAndLegacyManagerFallsBack() async throws {
        // Older 3-tier manager: permission_tier present, no permission_tiers or permission_tier_explicit.
        let threeTierHub = FakeHub()
        threeTierHub.on("GET", "/api/v1/assistant", json: #"""
        {"machine_id":"m1","launcher":"claude","cwd":"/a","conversations":[],"manager":"assistant",
         "permission_tier":"auto","default_permission_mode":"auto"}
        """#)
        threeTierHub.on("GET", "/api/v1/model-config", json: #"{"purposes":[],"providers":[],"permission_tier":"auto"}"#)
        let threeTierModel = AgentPermissionsModel(deps: .init(
            api: { threeTierHub.client },
            hubFeatures: { [] },
            heldAssistant: { nil },
            savedAssistant: { _ in },
            toast: { _ in }
        ))
        await threeTierModel.load()
        #expect(threeTierModel.unifiedTierSupported)
        #expect(threeTierModel.unifiedTierExplicit)
        #expect(threeTierModel.unifiedTier == .auto)
        #expect(threeTierModel.unifiedTiers == [.default, .auto, .bypassPermissions])

        // Legacy pre-unification manager: permission_tier absent.
        let legacyHub = FakeHub()
        legacyHub.on("GET", "/api/v1/assistant", json: #"""
        {"machine_id":"m1","launcher":"claude","cwd":"/a","conversations":[],"manager":"assistant",
         "default_permission_mode":"default"}
        """#)
        legacyHub.on("GET", "/api/v1/model-config", json: #"{"purposes":[],"providers":[],"default_permission_mode":"default"}"#)
        let legacyModel = AgentPermissionsModel(deps: .init(
            api: { legacyHub.client },
            hubFeatures: { [] },
            heldAssistant: { nil },
            savedAssistant: { _ in },
            toast: { _ in }
        ))
        await legacyModel.load()
        #expect(!legacyModel.unifiedTierSupported)
    }

    @Test func unconfirmedOrMismatchedManagerEchoFailsSaveWithoutUpdatingSavedState() async throws {
        let hub = FakeHub()
        hub.on("GET", "/api/v1/assistant", json: #"""
        {"machine_id":"m1","launcher":"claude","cwd":"/a","conversations":[],"manager":"assistant",
         "permission_tier":"default","permission_tier_explicit":true,
         "permission_tiers":["default","acceptEdits","auto","bypassPermissions"]}
        """#)
        hub.on("GET", "/api/v1/model-config", json: #"{"purposes":[],"providers":[],"permission_tier":"default"}"#)
        // Echo wrong manager on PUT.
        hub.on("PUT", "/api/v1/assistant", json: #"""
        {"machine_id":"m1","launcher":"claude","cwd":"/a","conversations":[],"manager":"other-manager",
         "permission_tier":"auto","permission_tier_explicit":true}
        """#)

        var saved = 0
        var toasts: [Toast] = []
        let model = AgentPermissionsModel(deps: .init(
            api: { hub.client },
            hubFeatures: { [] },
            heldAssistant: { nil },
            savedAssistant: { _ in saved += 1 },
            toast: { toasts.append($0) }
        ))
        await model.load()
        let ok = await model.saveUnifiedTier(.auto, confirmFullAccess: false)
        #expect(!ok)
        #expect(saved == 0)
        #expect(model.unifiedTier == .default)
        #expect(toasts.last?.style == .error)
    }

    // MARK: - Cursor & Follow-Up Compatibility

    @Test func cursorEffectiveTierMatchesWebPrecedence() {
        // Explicit 4-tier manager: authoritative immediately without probing /model-config.
        #expect(UnifiedPermissionTier.effectiveCursorTier(
            assistantTier: "acceptEdits",
            assistantTierExplicit: true,
            persistedModelConfigTier: nil
        ) == "acceptEdits")
        #expect(!UnifiedPermissionTier.shouldProbeModelConfigForCursor(
            assistantTier: "acceptEdits",
            assistantTierExplicit: true
        ))

        // Unpersisted 4-tier fresh install: probes /model-config, gets nil -> falls back to legacy Cursor picker.
        #expect(UnifiedPermissionTier.shouldProbeModelConfigForCursor(
            assistantTier: "default",
            assistantTierExplicit: false
        ))
        #expect(UnifiedPermissionTier.effectiveCursorTier(
            assistantTier: "default",
            assistantTierExplicit: false,
            persistedModelConfigTier: nil
        ) == nil)

        // Older configured 3-tier manager: omits permission_tier_explicit, /model-config returns persisted tier -> unified wins.
        #expect(UnifiedPermissionTier.shouldProbeModelConfigForCursor(
            assistantTier: "auto",
            assistantTierExplicit: nil
        ))
        #expect(UnifiedPermissionTier.effectiveCursorTier(
            assistantTier: "auto",
            assistantTierExplicit: nil,
            persistedModelConfigTier: "auto"
        ) == "auto")

        // Legacy pre-unification manager: no permission_tier -> no probe, nil.
        #expect(!UnifiedPermissionTier.shouldProbeModelConfigForCursor(
            assistantTier: nil,
            assistantTierExplicit: nil
        ))
        #expect(UnifiedPermissionTier.effectiveCursorTier(
            assistantTier: nil,
            assistantTierExplicit: nil,
            persistedModelConfigTier: nil
        ) == nil)
    }

    @Test func agentFollowUpDetectsUnifiedPermissionTierAndBlocksLegacyWrites() async throws {
        let unifiedJSON = #"""
        {"machine_id":"box","launcher":"claude","cwd":"/a","conversations":[],"manager":"assistant",
         "permission_tier":"auto","orchestration_policy":"guided","default_permission_mode":"auto","park_watch_auto_approve":false}
        """#
        let unified = try JSON.decoder.decode(APIClient.AssistantState.self, from: Data(unifiedJSON.utf8))
        #expect(AgentFollowUpModel.unifiedPermissionTier(in: unified) == "auto")
        #expect(AgentFollowUpModel.offered(unified))

        let hub = FakeHub()
        hub.on("GET", "/api/v1/assistant", json: unifiedJSON)
        hub.on("PUT", "/api/v1/assistant", json: unifiedJSON)
        let followUp = AgentFollowUpModel(deps: .init(api: { hub.client }, held: { nil }, saved: { _ in }, toast: { _ in }))
        await followUp.load()
        await followUp.chooseOrchestrationPolicy("autonomous")
        await followUp.set(.orchestrationPolicy("autonomous", confirmAutonomous: true))
        await followUp.set(.defaultPermission("bypassPermissions"))
        #expect(!followUp.autonomousConfirmShown)
        #expect(hub.sent("PUT", "/api/v1/assistant").isEmpty)

        let watchModel = ParkWatchAutoApproveModel(on: false, deps: .init(api: { hub.client }, held: { nil }, saved: { _ in }, toast: { _ in }))
        await watchModel.toggle(to: true, state: unified)
        #expect(watchModel.value == false)
        #expect(hub.sent("PUT", "/api/v1/assistant").isEmpty)

        let legacy = try JSON.decoder.decode(
            APIClient.AssistantState.self,
            from: Data(#"{"machine_id":"box","launcher":"claude","cwd":"/a","conversations":[],"manager":"assistant","orchestration_policy":"guided"}"#.utf8)
        )
        #expect(AgentFollowUpModel.unifiedPermissionTier(in: legacy) == nil)
    }

    @Test func demoHubSupportsUnifiedPermissionTierWritesAndConfirmationGuard() async throws {
        DemoHub.install()
        DemoHub.shared.reset()
        defer { DemoHub.shared.reset() }
        let api = APIClient(config: .demo)

        var safe = APIClient.AssistantConfigBody()
        safe.permissionTier = "acceptEdits"
        let saved = try await api.setAssistant(safe)
        #expect(saved.permissionTier == "acceptEdits")
        #expect(saved.permissionTierExplicit == true)
        #expect(saved.permissionTiers == ["default", "acceptEdits", "auto", "bypassPermissions"])

        var unconfirmedFull = APIClient.AssistantConfigBody()
        unconfirmedFull.permissionTier = "bypassPermissions"
        await #expect(throws: APIError.self) { _ = try await api.setAssistant(unconfirmedFull) }

        var confirmedFull = APIClient.AssistantConfigBody()
        confirmedFull.permissionTier = "bypassPermissions"
        confirmedFull.confirmAutonomous = true
        let fullSaved = try await api.setAssistant(confirmedFull)
        #expect(fullSaved.permissionTier == "bypassPermissions")
        #expect(fullSaved.orchestrationPolicy == "autonomous")
        #expect(fullSaved.parkWatchAutoApprove == true)
    }

    @Test func settingsV2RegistryMarksAutomationModifiedForNonDefaultPermissionTier() {
        var state = APIClient.AssistantState(machineID: "node", launcher: "claude", cwd: "/work", conversations: [])
        state.permissionTier = "default"
        #expect(SettingsV2Registry.modifiedCategories(state: state).isEmpty)
        state.permissionTier = "acceptEdits"
        #expect(SettingsV2Registry.modifiedCategories(state: state) == [.automation])
        state.permissionTier = "auto"
        #expect(SettingsV2Registry.modifiedCategories(state: state) == [.automation])
        state.permissionTier = "bypassPermissions"
        #expect(SettingsV2Registry.modifiedCategories(state: state) == [.automation])
    }

    @Test func renderUnifiedPermissionTierScreenshotsWhenRequested() async throws {
        guard let dir = ProcessInfo.processInfo.environment["PERSONA_SHOTS"] else { return }
        try FileManager.default.createDirectory(atPath: dir, withIntermediateDirectories: true)

        let scene = try #require(UIApplication.shared.connectedScenes.compactMap { $0 as? UIWindowScene }.first)
        let folder = FileManager.default.temporaryDirectory.appending(path: "unified-perm-shots-\(UUID().uuidString)")
        let appModel = AppModel(stateFolder: folder)
        appModel.forgetRestoredForTests()

        let hub = FakeHub()
        hub.on("GET", "/api/v1/assistant", json: #"""
        {"machine_id":"m1","launcher":"claude","cwd":"/a","conversations":[],"manager":"assistant",
         "permission_tier":"acceptEdits","permission_tier_explicit":false,
         "permission_tiers":["default","acceptEdits","auto","bypassPermissions"],
         "default_permission_mode":"acceptEdits",
         "agent_card_supervision":"main_only",
         "approval_plain_explain":false}
        """#)
        hub.on("GET", "/api/v1/model-config", json: #"""
        {"purposes":[],"providers":[{"id":"launcher.claude","name":"Claude Code","kind":"launcher","agent":"claude"}],
         "default_permission_mode":""}
        """#)
        let permModel = AgentPermissionsModel(deps: .init(
            api: { hub.client },
            hubFeatures: { [AgentPermissionsModel.modelRolesFeature] },
            heldAssistant: { nil },
            savedAssistant: { _ in },
            toast: { _ in }
        ))
        await permModel.load()

        for scheme: ColorScheme in [.light, .dark] {
            let window = UIWindow(windowScene: scene)
            window.frame = CGRect(x: 0, y: 0, width: 390, height: 960)
            let root = NavigationStack {
                Form { AgentPermissionsSections(injectedModel: permModel) }
                    .themedGroupedPage()
                    .navigationTitle(String(localized: "Default Permissions"))
                    .navigationBarTitleDisplayMode(.inline)
            }
            .environment(appModel)
            .environment(\.colorScheme, scheme)
            window.rootViewController = UIHostingController(rootView: root)
            window.overrideUserInterfaceStyle = scheme == .dark ? .dark : .light
            window.backgroundColor = .systemBackground
            window.isHidden = false
            window.layoutIfNeeded()
            try? await Task.sleep(for: .milliseconds(250))
            let image = UIGraphicsImageRenderer(bounds: window.bounds).image { _ in
                window.drawHierarchy(in: window.bounds, afterScreenUpdates: true)
            }
            let tag = scheme == .dark ? "dark" : "light"
            try? image.pngData()?.write(to: URL(fileURLWithPath: "\(dir)/ios-unified-permissions-\(tag).png"))
            window.isHidden = true
        }
    }
}
