import Foundation
import PersonaWire
import Testing
@testable import Persona

private actor ModelSwitchAllRequestGate {
    private var entered = false
    private var enteredContinuation: CheckedContinuation<Void, Never>?
    private var releaseContinuation: CheckedContinuation<Void, Never>?

    func pause() async {
        entered = true
        enteredContinuation?.resume()
        enteredContinuation = nil
        await withCheckedContinuation { releaseContinuation = $0 }
    }

    func waitUntilEntered() async {
        if entered { return }
        await withCheckedContinuation { enteredContinuation = $0 }
    }

    func release() {
        releaseContinuation?.resume()
        releaseContinuation = nil
    }
}

@MainActor
struct ModelSwitchAllModelTests {
    private static let sourcesJSON = """
    {
      "balanced": true,
      "background_opt_in": true,
      "sources": [
        {
          "provider": "launcher.claude",
          "name": "Claude Code",
          "group": "launcher",
          "agent": "claude",
          "health": "ok",
          "quota_left_percent": 78,
          "default_model": "claude-opus-5-5",
          "models": [
            {"id": "claude-opus-5-5", "name": "Opus 5.5", "efforts": ["low", "medium", "high"], "default_effort": "high"},
            {"id": "claude-sonnet-5-5", "name": "Sonnet 5.5", "efforts": ["low", "medium"], "default_effort": "medium"}
          ]
        },
        {
          "provider": "launcher.codex",
          "name": "Codex",
          "group": "launcher",
          "agent": "codex",
          "health": "limited",
          "health_note": "5h window at 18%",
          "quota_left_percent": 18,
          "default_model": "gpt-5.5-codex",
          "models": [
            {"id": "gpt-5.5-codex", "name": "GPT-5.5 Codex", "efforts": ["low", "medium", "high"], "default_effort": "medium"}
          ]
        },
        {
          "provider": "launcher.managed",
          "name": "Managed Fast",
          "group": "managed",
          "agent": "claude",
          "health": "ok",
          "quota_left_percent": 92,
          "models": [
            {"id": "claude-haiku-5-5", "name": "Haiku 5.5", "efforts": ["low"], "default_effort": "low"}
          ]
        },
        {
          "provider": "api.direct",
          "name": "Direct API",
          "group": "api",
          "health": "down",
          "health_note": "Offline",
          "models": []
        }
      ]
    }
    """

    private static let pinsJSON = """
    {
      "pins": [
        {"direction_id": "lead-active", "provider": "launcher.claude", "model": "claude-opus-5-5", "effort": "high"},
        {"direction_id": "lead-retired", "provider": "launcher.codex", "model": "gpt-5.5-codex"}
      ],
      "leads": [
        {"direction_id": "lead-active", "title": "Release readiness", "pinned": true},
        {"direction_id": "lead-open", "title": "Onboarding", "pinned": false}
      ]
    }
    """

    private static let picksJSON = """
    {
      "conversations": [
        {
          "session_id": "lead-active",
          "machine_id": "server",
          "title": "Release readiness",
          "current": {"provider": "launcher.claude", "model": "claude-opus-5-5"},
          "role": "supervisor",
          "pinned": true
        },
        {
          "session_id": "conv-pinned",
          "machine_id": "server",
          "title": "Design review",
          "current": {"provider": "launcher.claude", "model": "claude-sonnet-5-5"},
          "role": "other",
          "pinned": true
        },
        {
          "session_id": "conv-free",
          "machine_id": "server",
          "title": "Daily chat",
          "current": {"provider": "launcher.claude", "model": "claude-haiku-5-5"},
          "role": "main",
          "pinned": false
        }
      ],
      "routines": []
    }
    """

    @Test func inheritanceCatalogGatesSwitchAllBySelectedManager() async {
        let hub = FakeHub()
        hub.on("GET", "/api/v1/model-config") { req in
            let isWork = req.headers["X-Persona-Manager"] == "work"
            let switchAll = isWork ? "true" : "false"
            return Data("""
            {
              "purposes": [],
              "providers": [],
              "overrides_revision": "rev-42",
              "switch_all": \(switchAll)
            }
            """.utf8)
        }

        let workPage = ModelConfigurationModel(deps: .init(api: { hub.client }))
        workPage.owner = .manager("work")
        await workPage.load()
        #expect(workPage.switchAllSupported == true)
        #expect(workPage.overridesRevision == "rev-42")
        #expect(hub.sent("GET", "/api/v1/model-config").first?.query["view"] == "inheritance")
        #expect(hub.sent("GET", "/api/v1/model-config").first?.headers["X-Persona-Manager"] == "work")

        let defaultPage = ModelConfigurationModel(deps: .init(api: { hub.client }))
        defaultPage.owner = .defaultAssistant
        await defaultPage.load()
        #expect(defaultPage.switchAllSupported == false)
    }

    @Test func switchSources404HidesCleanlyWithoutError() async {
        let hub = FakeHub()
        hub.on("GET", "/api/v1/model-config/switch-sources") { _ in
            throw APIError(status: 404, message: "not found")
        }
        let model = ModelSwitchAllModel(deps: .init(api: { hub.client }))
        await model.loadSources()
        #expect(model.unavailable == true)
        #expect(model.error == nil)
        #expect(model.sources == nil)
    }

    @Test func singleSourceOptionsDefaultOffAndTiersModeRulesHold() async throws {
        let hub = FakeHub()
        hub.on("GET", "/api/v1/model-config/switch-sources", json: Self.sourcesJSON)
        let model = ModelSwitchAllModel(deps: .init(api: { hub.client }))
        await model.loadSources()

        #expect(model.followDefaults == false)
        #expect(model.includeBackground == false)
        #expect(model.includeOverrides == false)
        #expect(model.includeTiers == false)
        #expect(model.replaceBalancedTiers == false)
        #expect(model.clearRoutines == false)
        #expect(model.balancedSupported == true)
        #expect(model.backgroundOptInSupported == true)
        #expect(model.groupedSources.count == 3)
        #expect(model.pinSources.map(\.provider) == ["launcher.claude", "launcher.codex", "launcher.managed"])

        // Health note and quota percent formatting.
        let codexRow = try #require(model.groupedSources.flatMap(\.items).first { $0.source.provider == "launcher.codex" })
        #expect(codexRow.status?.contains("5h window at 18%") == true)
        #expect(codexRow.status?.contains("18%") == true)

        model.pickSource("launcher.codex")
        model.pickModel("gpt-5.5-codex")
        model.pickEffort("high")

        // includeBackground defaults off, omits include_background in JSON, and sends true only once opted in.
        let defaultReq = model.buildRequest(dryRun: true, revision: "rev-1")
        #expect(defaultReq.includeBackground == nil)
        let defaultDict = try #require(try JSONSerialization.jsonObject(with: try JSONEncoder().encode(defaultReq)) as? [String: Any])
        #expect(defaultDict["include_background"] == nil)

        model.setIncludeBackground(true)
        #expect(model.includeBackground == true)
        let optedInReq = model.buildRequest(dryRun: true, revision: "rev-1")
        #expect(optedInReq.includeBackground == true)
        let optedInDict = try #require(try JSONSerialization.jsonObject(with: try JSONEncoder().encode(optedInReq)) as? [String: Any])
        #expect(optedInDict["include_background"] as? Bool == true)

        model.setIncludeBackground(false)
        let optedOutReq = model.buildRequest(dryRun: true, revision: "rev-1")
        #expect(optedOutReq.includeBackground == nil)
        let optedOutDict = try #require(try JSONSerialization.jsonObject(with: try JSONEncoder().encode(optedOutReq)) as? [String: Any])
        #expect(optedOutDict["include_background"] == nil)

        // replaceBalancedTiers cannot turn on while includeTiers is off.
        model.setReplaceBalancedTiers(true)
        #expect(model.replaceBalancedTiers == false)
        #expect(model.buildRequest(dryRun: true, revision: "rev-1").tiersMode == nil)

        // Turning on includeTiers defaults tiers_mode to keep_balanced.
        model.setIncludeTiers(true)
        #expect(model.buildRequest(dryRun: true, revision: "rev-1").tiersMode == .keepBalanced)

        // Enabling replaceBalancedTiers sends tiers_mode=all; disabling includeTiers resets it.
        model.setReplaceBalancedTiers(true)
        #expect(model.buildRequest(dryRun: true, revision: "rev-1").tiersMode == .allValue)
        model.setIncludeTiers(false)
        #expect(model.replaceBalancedTiers == false)
        #expect(model.buildRequest(dryRun: true, revision: "rev-1").tiersMode == nil)
    }

    @Test func balancedPoolModeRequiresTwoLauncherOrManagedSourcesAndOmitsTiersMode() async throws {
        let hub = FakeHub()
        hub.on("GET", "/api/v1/model-config/switch-sources", json: Self.sourcesJSON)
        let model = ModelSwitchAllModel(deps: .init(api: { hub.client }))
        await model.loadSources()

        model.pickMode(.balanced)
        #expect(model.isBalanced == true)
        #expect(model.canPreview == false)

        model.toggleBalancedSource("launcher.claude")
        #expect(model.canPreview == false)

        model.toggleBalancedSource("launcher.codex")
        #expect(model.canPreview == true)
        model.pickBalancedModel(provider: "launcher.claude", model: "claude-sonnet-5-5")

        let req = model.buildRequest(dryRun: true, revision: "rev-9")
        #expect(req.provider == "launcher.claude")
        #expect(req.sources?.count == 2)
        #expect(req.sources?[0].model == "claude-sonnet-5-5")
        #expect(req.includeBackground == nil)
        let defaultDict = try #require(try JSONSerialization.jsonObject(with: try JSONEncoder().encode(req)) as? [String: Any])
        #expect(defaultDict["include_background"] == nil)
        #expect(req.includeTiers == true)
        #expect(req.tiersMode == nil)

        model.setIncludeBackground(true)
        let optedInReq = model.buildRequest(dryRun: true, revision: "rev-9")
        #expect(optedInReq.includeBackground == true)
        let optedInDict = try #require(try JSONSerialization.jsonObject(with: try JSONEncoder().encode(optedInReq)) as? [String: Any])
        #expect(optedInDict["include_background"] as? Bool == true)
    }

    @Test func olderManagerRequiresConfirmationAndOmitsIncludeBackground() async throws {
        let legacySourcesJSON = Self.sourcesJSON.replacingOccurrences(of: "\"background_opt_in\": true,\n", with: "")
        let hub = FakeHub()
        hub.on("GET", "/api/v1/model-config/switch-sources", json: legacySourcesJSON)
        hub.on("POST", "/api/v1/model-config/switch-all") { req in
            let dict = try JSONSerialization.jsonObject(with: req.body ?? Data()) as? [String: Any]
            // Simulate an older Manager's strict RejectUnknownMembers(true) decoder.
            if dict?["include_background"] != nil {
                throw APIError(status: 400, message: "unknown field include_background")
            }
            return Data("""
            {
              "dry_run": \(dict?["dry_run"] as? Bool == true),
              "applied": \(dict?["dry_run"] as? Bool != true),
              "revision": "rev-1",
              "target": {"provider": "launcher.codex", "provider_name": "Codex", "model": "gpt-5.5-codex"},
              "changes": [{
                "kind": "default",
                "id": "assistant",
                "name": "Conversation defaults",
                "before": {"provider": "launcher.claude", "provider_name": "Claude Code"},
                "after": {"provider": "launcher.codex", "provider_name": "Codex"}
              }],
              "skipped": [],
              "conversations": [],
              "undo_receipt": "legacy-receipt"
            }
            """.utf8)
        }

        let model = ModelSwitchAllModel(deps: .init(api: { hub.client }, revision: { "rev-1" }))
        await model.loadSources()
        #expect(model.backgroundOptInSupported == false)
        #expect(model.needsLegacyBackgroundConfirmation == true)

        // The confirmation is separate from the new-manager opt-in and is required before Apply.
        model.setIncludeBackground(true)
        #expect(model.includeBackground == false)

        // Preview omits include_background and succeeds against strict older Manager.
        model.pickSource("launcher.codex")
        let singleReq = model.buildRequest(dryRun: true, revision: "rev-1")
        #expect(singleReq.includeBackground == nil)
        let singleDict = try #require(try JSONSerialization.jsonObject(with: try JSONEncoder().encode(singleReq)) as? [String: Any])
        #expect(singleDict["include_background"] == nil)
        #expect(await model.runPreview() == true)
        #expect(model.canApply == false)
        #expect(await model.runApply() == false)
        #expect(hub.sent("POST", "/api/v1/model-config/switch-all").count == 1)

        model.confirmLegacyBackgroundSwitch(true)
        #expect(model.legacyBackgroundConfirmed == true)
        #expect(model.canApply == false) // The acknowledgment invalidates an earlier preview.
        #expect(await model.runPreview() == true)
        #expect(model.canApply == true)
        #expect(await model.runApply() == true)
        let requests = hub.sent("POST", "/api/v1/model-config/switch-all")
        #expect(requests.count == 3)
        for request in requests {
            let payload = try #require(try JSONSerialization.jsonObject(with: request.body ?? Data()) as? [String: Any])
            #expect(payload["include_background"] == nil)
        }
        #expect(model.applied?.undoReceipt?.rawValue == "legacy-receipt")

        model.confirmLegacyBackgroundSwitch(true)
        model.close()
        #expect(model.legacyBackgroundConfirmed == false)
        #expect(model.preview == nil)
        #expect(model.canApply == false)

        model.confirmLegacyBackgroundSwitch(true)
        await model.loadSources(force: true)
        #expect(model.legacyBackgroundConfirmed == false)

        model.confirmLegacyBackgroundSwitch(true)
        model.owner = .manager("another")
        #expect(model.legacyBackgroundConfirmed == false)
        #expect(model.sources == nil)
    }

    @Test func closingDuringPreviewDiscardsTheLateResponse() async throws {
        let hub = FakeHub()
        let gate = ModelSwitchAllRequestGate()
        hub.on("GET", "/api/v1/model-config/switch-sources", json: Self.sourcesJSON)
        hub.onAsync("POST", "/api/v1/model-config/switch-all") { _ in
            await gate.pause()
            return Data("""
            {
              "dry_run": true,
              "applied": false,
              "revision": "rev-1",
              "target": {"provider": "launcher.codex", "provider_name": "Codex", "model": "gpt-5.5-codex"},
              "changes": [],
              "skipped": [],
              "conversations": []
            }
            """.utf8)
        }
        let model = ModelSwitchAllModel(deps: .init(api: { hub.client }, revision: { "rev-1" }))
        await model.loadSources()
        model.pickSource("launcher.codex")

        let pending = Task { await model.runPreview() }
        await gate.waitUntilEntered()
        model.close()
        await gate.release()
        #expect(await pending.value == false)
        #expect(model.preview == nil)
        #expect(model.busy == nil)
        #expect(model.error == nil)
    }

    // #33872 review: dismissing the page while sources load must not leave it on the loading state when reopened.
    @Test func closingWhileSourcesLoadResetsLoadingAndReopeningLoadsAgain() async throws {
        let hub = FakeHub()
        let gate = ModelSwitchAllRequestGate()
        var loads = 0
        hub.onAsync("GET", "/api/v1/model-config/switch-sources") { _ in
            loads += 1
            if loads == 1 { await gate.pause() }
            return Data(Self.sourcesJSON.utf8)
        }
        let model = ModelSwitchAllModel(deps: .init(api: { hub.client }))

        let pending = Task { await model.loadSources() }
        await gate.waitUntilEntered()
        #expect(model.loadingSources == true)
        model.close()
        #expect(model.loadingSources == false)
        await gate.release()
        await pending.value
        #expect(model.loadingSources == false)
        #expect(model.sources == nil) // The dismissed page's late answer is dropped.

        await model.loadSources()
        #expect(loads == 2)
        #expect(model.sources?.count == 4)
        #expect(model.loadingSources == false)
    }

    @Test func aChoiceChangeWhileSourcesLoadKeepsTheirAnswer() async throws {
        let hub = FakeHub()
        let gate = ModelSwitchAllRequestGate()
        hub.onAsync("GET", "/api/v1/model-config/switch-sources") { _ in
            await gate.pause()
            return Data(Self.sourcesJSON.utf8)
        }
        let model = ModelSwitchAllModel(deps: .init(api: { hub.client }))

        let pending = Task { await model.loadSources() }
        await gate.waitUntilEntered()
        model.setFollowDefaults(true)
        await gate.release()
        await pending.value
        #expect(model.sources?.count == 4)
        #expect(model.loadingSources == false)
        #expect(model.followDefaults == true)
    }

    // #33872 review: a write that succeeds after the choice changed or the page closed keeps its Undo and reloads.
    @Test(arguments: [false, true])
    func applyInFlightLocksTheChoiceAndKeepsItsResult(closes: Bool) async throws {
        let hub = FakeHub()
        let gate = ModelSwitchAllRequestGate()
        var reloads = 0
        hub.on("GET", "/api/v1/model-config/switch-sources", json: Self.sourcesJSON)
        hub.on("GET", "/api/v1/model-config/direction-pins", json: Self.pinsJSON)
        hub.on("GET", "/api/v1/model-config/conversation-picks", json: Self.picksJSON)
        hub.onAsync("POST", "/api/v1/model-config/switch-all") { req in
            let decoded = try JSONDecoder().decode(ModelSwitchAllRequest.self, from: req.body ?? Data())
            if !decoded.dryRun { await gate.pause() }
            let receipt = decoded.dryRun ? "" : #","undo_receipt":"rcpt-123""#
            return Data("""
            {
              "dry_run": \(decoded.dryRun),
              "applied": \(!decoded.dryRun),
              "revision": "rev-2",
              "target": {"provider": "launcher.codex", "provider_name": "Codex", "model": "gpt-5.5-codex"},
              "changes": [
                {
                  "kind": "default",
                  "id": "assistant",
                  "name": "Conversation defaults",
                  "before": {"provider": "launcher.claude", "model": "claude-opus-5-5"},
                  "after": {"provider": "launcher.codex", "model": "gpt-5.5-codex"}
                }
              ],
              "skipped": [],
              "conversations": []
              \(receipt)
            }
            """.utf8)
        }
        let model = ModelSwitchAllModel(deps: .init(
            api: { hub.client },
            revision: { "rev-1" },
            reloadCatalog: { reloads += 1 }
        ))
        await model.loadSources()
        model.pickSource("launcher.codex")
        #expect(await model.runPreview() == true)
        #expect(model.canApply)

        let pending = Task { await model.runApply() }
        await gate.waitUntilEntered()
        #expect(model.choicesLocked)
        if closes {
            model.close()
            #expect(model.busy == nil)
        } else {
            model.pickSource("launcher.claude")
            model.pickMode(.balanced)
            model.setFollowDefaults(true)
            model.setIncludeOverrides(true)
            #expect(model.provider == "launcher.codex")
            #expect(model.mode == .single)
            #expect(model.followDefaults == false)
            #expect(model.includeOverrides == false)
        }
        await gate.release()
        #expect(await pending.value == true)
        #expect(model.applied?.undoReceipt?.rawValue == "rcpt-123")
        #expect(reloads == 1)
        #expect(model.busy == nil)
        #expect(model.choicesLocked == false)
    }

    @Test func applyResultIsDroppedAfterAManagerChange() async throws {
        let hub = FakeHub()
        let gate = ModelSwitchAllRequestGate()
        var reloads = 0
        hub.on("GET", "/api/v1/model-config/switch-sources", json: Self.sourcesJSON)
        hub.onAsync("POST", "/api/v1/model-config/switch-all") { req in
            let decoded = try JSONDecoder().decode(ModelSwitchAllRequest.self, from: req.body ?? Data())
            if !decoded.dryRun { await gate.pause() }
            let receipt = decoded.dryRun ? "" : #","undo_receipt":"rcpt-123""#
            return Data("""
            {
              "dry_run": \(decoded.dryRun),
              "applied": \(!decoded.dryRun),
              "revision": "rev-2",
              "target": {"provider": "launcher.codex", "provider_name": "Codex", "model": "gpt-5.5-codex"},
              "changes": [
                {
                  "kind": "default",
                  "id": "assistant",
                  "name": "Conversation defaults",
                  "before": {"provider": "launcher.claude", "model": "claude-opus-5-5"},
                  "after": {"provider": "launcher.codex", "model": "gpt-5.5-codex"}
                }
              ],
              "skipped": [],
              "conversations": []
              \(receipt)
            }
            """.utf8)
        }
        let model = ModelSwitchAllModel(deps: .init(
            api: { hub.client },
            revision: { "rev-1" },
            reloadCatalog: { reloads += 1 }
        ))
        await model.loadSources()
        model.pickSource("launcher.codex")
        #expect(await model.runPreview() == true)

        let pending = Task { await model.runApply() }
        await gate.waitUntilEntered()
        model.owner = .manager("another")
        await gate.release()
        #expect(await pending.value == false)
        #expect(model.applied == nil)
        #expect(reloads == 0)
    }

    @Test func previewPartitionsPinnedSkipsAndFormatsFriendlyConversationRows() async throws {
        let hub = FakeHub()
        hub.on("GET", "/api/v1/model-config/switch-sources", json: Self.sourcesJSON)
        hub.on("POST", "/api/v1/model-config/switch-all", json: """
        {
          "dry_run": true,
          "applied": false,
          "revision": "rev-1",
          "target": {"provider": "launcher.codex", "provider_name": "Codex", "model": "gpt-5.5-codex"},
          "changes": [
            {
              "kind": "preset",
              "id": "fast",
              "name": "Fast tier",
              "before": {"provider": "launcher.claude", "provider_name": "Claude Code", "model": "claude-opus-5-5"},
              "after": {"provider": "launcher.codex", "provider_name": "Codex", "model": "gpt-5.5-codex"},
              "balanced": false
            }
          ],
          "skipped": [
            {"kind": "default", "id": "kb", "name": "Information processing", "code": "background_kept", "reason": "Kept unchanged by default due to high-frequency calls."},
            {"kind": "override", "id": "translate", "name": "Translation", "code": "already_matches", "reason": "Already matches"},
            {"kind": "conversation", "id": "lead-active", "name": "Release readiness", "code": "pinned_direction", "reason": "Direction pinned"},
            {"kind": "conversation", "id": "conv-pinned", "name": "Design review", "code": "pinned_conversation", "reason": "Conversation pinned"}
          ],
          "conversations": [
            {
              "session_id": "conv-main",
              "machine_id": "server",
              "title": "Main chat",
              "current": {"provider": "launcher.claude", "provider_name": "Claude Code", "model": "claude-sonnet-5-5"},
              "role": "main",
              "source": "app",
              "picked_at": "2026-12-14T15:50:00Z",
              "other_engine": true,
              "launcher_change": true
            }
          ]
        }
        """)

        let fixedNow = try #require(ModelSwitchAllLogic.parseDate("2026-12-14T16:00:00Z"))
        let model = ModelSwitchAllModel(deps: .init(api: { hub.client }, revision: { "rev-1" }, now: { fixedNow }))
        await model.loadSources()
        model.pickSource("launcher.codex")
        model.setIncludeTiers(true)
        model.setReplaceBalancedTiers(true)
        model.setFollowDefaults(true)

        let ok = await model.runPreview()
        #expect(ok == true)
        #expect(model.showsReplaceBalancedPreview == true)
        #expect(model.previewBackgroundSkips.map(\.code) == [.backgroundKept])
        #expect(model.previewPinnedSkips.map(\.code) == [.pinnedDirection, .pinnedConversation])
        #expect(model.previewOtherSkips.map(\.code) == [.alreadyMatches])
        let changeRow = try #require(model.previewChangeRows.first)
        #expect(changeRow.detail.contains("Opus 5.5"))
        #expect(changeRow.detail.contains("GPT-5.5 Codex"))
        let convRow = try #require(model.previewConversationRows.first)
        #expect(convRow.role != nil)
        #expect(convRow.detail.contains("Sonnet 5.5"))
        #expect(convRow.badgeIsHandoff == true)
        #expect(convRow.badge != nil)
    }

    @Test func applyConflictReloadsCatalogAndUndoHandlesSuccessExpiredAndConflict() async throws {
        let hub = FakeHub()
        var currentRev = "rev-1"
        var reloads = 0
        var restoreStatus = 200
        hub.on("GET", "/api/v1/model-config/switch-sources", json: Self.sourcesJSON)
        hub.on("GET", "/api/v1/model-config/direction-pins", json: Self.pinsJSON)
        hub.on("GET", "/api/v1/model-config/conversation-picks", json: Self.picksJSON)
        hub.on("POST", "/api/v1/model-config/switch-all") { req in
            let decoded = try JSONDecoder().decode(ModelSwitchAllRequest.self, from: req.body ?? Data())
            if decoded.expectedRevision != currentRev {
                throw APIError(status: 409, message: "stale revision")
            }
            let receipt = decoded.dryRun ? "" : #","undo_receipt":"rcpt-123""#
            return Data("""
            {
              "dry_run": \(decoded.dryRun),
              "applied": \(!decoded.dryRun),
              "revision": "rev-2",
              "target": {"provider": "launcher.codex", "provider_name": "Codex", "model": "gpt-5.5-codex"},
              "changes": [
                {
                  "kind": "default",
                  "id": "assistant",
                  "name": "Conversation defaults",
                  "before": {"provider": "launcher.claude", "model": "claude-opus-5-5"},
                  "after": {"provider": "launcher.codex", "model": "gpt-5.5-codex"}
                }
              ],
              "skipped": [],
              "conversations": []
              \(receipt)
            }
            """.utf8)
        }
        hub.on("POST", "/api/v1/model-config/overrides/restore") { _ in
            if restoreStatus == 410 { throw APIError(status: 410, message: "expired") }
            if restoreStatus == 409 { throw APIError(status: 409, message: "changed") }
            return Data(#"{"revision":"rev-3","restored":[],"counts":{"total":0,"by_root":{},"plugins":0}}"#.utf8)
        }

        let model = ModelSwitchAllModel(deps: .init(
            api: { hub.client },
            revision: { currentRev },
            reloadCatalog: {
                reloads += 1
                currentRev = "rev-2"
            }
        ))
        model.owner = .manager("work")
        await model.loadSources()
        model.pickSource("launcher.codex")

        // Preview succeeds on rev-1.
        #expect(await model.runPreview() == true)
        #expect(hub.sent("POST", "/api/v1/model-config/switch-all").last?.headers["X-Persona-Manager"] == "work")

        // Simulate concurrent change before Apply -> 409 clears preview and reloads catalog.
        currentRev = "rev-stale-mismatch"
        // Give model old rev-1 while hub expects rev-stale-mismatch:
        model.revisionProvider = { "rev-1" }
        #expect(await model.runApply() == false)
        #expect(model.preview == nil)
        #expect(model.error != nil)
        #expect(reloads == 1)

        // Fresh preview + apply on rev-2.
        model.revisionProvider = { currentRev }
        #expect(await model.runPreview() == true)
        #expect(await model.runApply() == true)
        #expect(model.applied?.undoReceipt?.rawValue == "rcpt-123")

        // Expired undo (410) clears undoReceipt and shows error.
        restoreStatus = 410
        #expect(await model.runUndo() == false)
        #expect(model.applied?.undoReceipt == nil)
        #expect(model.undoError != nil)

        // Re-apply and test successful undo.
        #expect(await model.runPreview() == true)
        #expect(await model.runApply() == true)
        restoreStatus = 200
        #expect(await model.runUndo() == true)
        #expect(model.applied == nil)
        #expect(model.undone == true)
        #expect(hub.sent("POST", "/api/v1/model-config/overrides/restore").last?.headers["X-Persona-Manager"] == "work")
    }

    @Test func acrossAgentsSavesImmediatelyAndShowsSegmentsOffNotice() async {
        let hub = FakeHub()
        var savedAcross = false
        hub.on("GET", "/api/v1/assistant") { _ in
            Data("""
            {"manager":"default","machine_id":"server","launcher":"claude","cwd":"/tmp","conversations":[],"follow_defaults_across_agents":\(savedAcross)}
            """.utf8)
        }
        hub.on("GET", "/api/v1/assistant/segments", json: #"{"enabled":false}"#)
        hub.on("PUT", "/api/v1/assistant") { req in
            let json = try JSONSerialization.jsonObject(with: req.body ?? Data()) as? [String: Any]
            savedAcross = (json?["follow_defaults_across_agents"] as? Bool) ?? false
            return Data("""
            {"manager":"default","machine_id":"server","launcher":"claude","cwd":"/tmp","conversations":[],"follow_defaults_across_agents":\(savedAcross)}
            """.utf8)
        }

        let model = ModelSwitchAllModel(deps: .init(api: { hub.client }))
        await model.loadAcross()
        #expect(model.across == .init(on: false, segments: false))

        let ok = await model.setAcross(true)
        #expect(ok == true)
        #expect(model.across == .init(on: true, segments: false))
        #expect(hub.sent("PUT", "/api/v1/assistant").count == 1)
    }

    @Test func directionPinsCountsWillSkipAndPinMutationsWork() async throws {
        let hub = FakeHub()
        var pinsBody = Self.pinsJSON
        hub.on("GET", "/api/v1/model-config/switch-sources", json: Self.sourcesJSON)
        hub.on("GET", "/api/v1/model-config/direction-pins") { _ in Data(pinsBody.utf8) }
        hub.on("GET", "/api/v1/model-config/conversation-picks", json: Self.picksJSON)
        hub.on("PUT", "/api/v1/model-config/direction-pins/lead-open") { req in
            let body = try JSONDecoder().decode(ModelDirectionPinRequest.self, from: req.body ?? Data())
            #expect(body.provider == "launcher.codex")
            #expect(body.model == "gpt-5.5-codex")
            return Data(#"{"direction_id":"lead-open","provider":"launcher.codex","model":"gpt-5.5-codex"}"#.utf8)
        }
        hub.on("DELETE", "/api/v1/model-config/direction-pins/lead-active") { _ in
            pinsBody = #"{"pins":[],"leads":[{"direction_id":"lead-active","title":"Release readiness","pinned":false}]}"#
            return Data(#"{"removed":true}"#.utf8)
        }

        let model = ModelSwitchAllModel(deps: .init(api: { hub.client }))
        await model.loadSources()
        await model.loadPinCounts()

        // Retired lead pin does not count; active lead is excluded from conversation count.
        #expect(model.pinnedDirectionsCount == 1)
        #expect(model.pinnedConversationsCount == 1)
        // Before followDefaults is on, willSkip counts directions only.
        #expect(model.willSkipText?.contains("1") == true)
        model.setFollowDefaults(true)
        #expect(model.willSkipText != nil)

        let openLead = try #require(model.directionLeadRows.first { $0.id == "lead-open" }?.lead)
        model.startPinEdit(for: openLead)
        model.pinDraft?.provider = "launcher.codex"
        model.pinDraft?.model = "gpt-5.5-codex"
        let savedNotice = await model.savePin()
        #expect(savedNotice?.contains("Onboarding") == true)
        #expect(savedNotice?.contains("GPT-5.5 Codex") == true)
        #expect(model.pinDraft == nil)

        let activeLead = try #require(model.directionLeadRows.first { $0.id == "lead-active" }?.lead)
        let clearedNotice = await model.clearPin(for: activeLead)
        #expect(clearedNotice?.contains("Release readiness") == true)
        #expect(model.pinnedDirectionsCount == 0)
    }

    @Test func conversationModelPinBodySendsOnlyPinnedWithoutModelFields() throws {
        let body = APIClient.ConversationModelPinBody(pinned: true, machineID: "server")
        let data = try JSONEncoder().encode(body)
        let dict = try #require(try JSONSerialization.jsonObject(with: data) as? [String: Any])
        #expect(dict["pinned"] as? Bool == true)
        #expect(dict["machine_id"] as? String == "server")
        #expect(dict["launcher"] == nil)
        #expect(dict["model"] == nil)
        #expect(dict["effort"] == nil)
        #expect(dict["runtime"] == nil)
        #expect(dict["channel"] == nil)

        let pickJSON = Data(#"{"launcher":"claude","model":"claude-opus-5-5","pinned":true}"#.utf8)
        let pick = try JSON.decoder.decode(ModelPick.self, from: pickJSON)
        #expect(pick.isPinned == true)
        #expect(pick.launcher == "claude")
    }

    @Test func duplicateDirectionPinsUseFirstPinForRowAndEditor() async throws {
        let hub = FakeHub()
        hub.on("GET", "/api/v1/model-config/direction-pins", json: """
        {
          "pins": [
            {"direction_id": "lead", "provider": "launcher.claude", "model": "first-model", "effort": "high"},
            {"direction_id": "lead", "provider": "launcher.codex", "model": "later-model", "effort": "low"}
          ],
          "leads": [{"direction_id": "lead", "title": "Release readiness", "pinned": true}]
        }
        """)
        hub.on("GET", "/api/v1/model-config/conversation-picks", json: Self.picksJSON)
        let model = ModelSwitchAllModel(deps: .init(api: { hub.client }))
        await model.loadPinCounts()

        #expect(model.pinnedDirectionsCount == 1)
        #expect(model.directionLeadRows.count == 1)
        let row = try #require(model.directionLeadRows.first)
        let pin = try #require(row.pin)
        #expect(pin.provider == "launcher.claude")
        #expect(pin.model == "first-model")
        #expect(pin.effort == "high")

        model.startPinEdit(for: row.lead)
        let draft = try #require(model.pinDraft)
        #expect(draft.provider == pin.provider)
        #expect(draft.model == pin.model)
        #expect(draft.effort == pin.effort)
    }

    // MARK: Cancellation, plain errors and stale answers

    @Test func aCancelledOrFailedSourceLoadWritesPlainErrorsOnlyWhenNotCancelled() async throws {
        let hub = FakeHub()
        hub.on("GET", "/api/v1/model-config/switch-sources", json: Self.sourcesJSON)
        let model = ModelSwitchAllModel(deps: .init(api: { hub.client }))
        await model.loadSources()
        #expect(model.sources?.count == 4)

        hub.on("GET", "/api/v1/model-config/switch-sources") { _ in throw CancellationError() }
        await model.loadSources(force: true)
        #expect(model.sources?.count == 4)
        #expect(model.error == nil)
        #expect(model.loadingSources == false)

        hub.on("GET", "/api/v1/model-config/switch-sources") { _ in throw URLError(.badServerResponse) }
        await model.loadSources(force: true)
        let text = try #require(model.error)
        #expect(text == String(localized: "Can't reach the hub"))
        #expect(!text.contains("NSURLErrorDomain") && !text.contains("error -"))
    }

    @Test func setAcrossCancellationRestoresValueAndPlainFailureIsSaid() async throws {
        let hub = FakeHub()
        hub.on("GET", "/api/v1/assistant") { _ in
            Data(#"{"manager":"default","machine_id":"server","launcher":"claude","cwd":"/tmp","conversations":[],"follow_defaults_across_agents":false}"#.utf8)
        }
        hub.on("GET", "/api/v1/assistant/segments", json: #"{"enabled":false}"#)
        hub.on("PUT", "/api/v1/assistant") { _ in throw CancellationError() }
        let model = ModelSwitchAllModel(deps: .init(api: { hub.client }))
        await model.loadAcross()
        #expect(model.across == .init(on: false, segments: false))
        #expect(await model.setAcross(true) == false)
        #expect(model.across == .init(on: false, segments: false))
        #expect(model.acrossError == nil)
        #expect(model.acrossBusy == false)

        hub.on("PUT", "/api/v1/assistant") { _ in throw URLError(.badServerResponse) }
        #expect(await model.setAcross(true) == false)
        let text = try #require(model.acrossError)
        #expect(text == String(localized: "Can't reach the hub"))
        #expect(!text.contains("NSURLErrorDomain") && !text.contains("error -"))
        #expect(model.across == .init(on: false, segments: false))
    }

    @Test func aStaleSetAcrossAnswerDoesNotWriteAfterAManagerChange() async {
        let hub = FakeHub()
        let gate = ModelSwitchAllRequestGate()
        hub.on("GET", "/api/v1/assistant") { _ in
            Data(#"{"manager":"default","machine_id":"server","launcher":"claude","cwd":"/tmp","conversations":[],"follow_defaults_across_agents":false}"#.utf8)
        }
        hub.on("GET", "/api/v1/assistant/segments", json: #"{"enabled":false}"#)
        hub.onAsync("PUT", "/api/v1/assistant") { _ in
            await gate.pause()
            return Data(#"{"manager":"default","machine_id":"server","launcher":"claude","cwd":"/tmp","conversations":[],"follow_defaults_across_agents":true}"#.utf8)
        }
        let model = ModelSwitchAllModel(deps: .init(api: { hub.client }))
        await model.loadAcross()
        let pending = Task { await model.setAcross(true) }
        await gate.waitUntilEntered()
        model.owner = .manager("another")
        await gate.release()
        #expect(await pending.value == false)
        #expect(model.across == nil)
        #expect(model.acrossError == nil)
        #expect(model.acrossBusy == false)
    }

    @Test func pinActionsAreSilentOnCancellationAndUsePlainErrors() async throws {
        let hub = FakeHub()
        hub.on("GET", "/api/v1/model-config/switch-sources", json: Self.sourcesJSON)
        hub.on("GET", "/api/v1/model-config/direction-pins", json: Self.pinsJSON)
        hub.on("GET", "/api/v1/model-config/conversation-picks", json: Self.picksJSON)
        hub.on("PUT", "/api/v1/model-config/direction-pins/lead-open") { _ in throw CancellationError() }
        hub.on("DELETE", "/api/v1/model-config/direction-pins/lead-active") { _ in throw CancellationError() }
        let model = ModelSwitchAllModel(deps: .init(api: { hub.client }))
        await model.loadSources()
        await model.loadPinCounts()
        let openLead = try #require(model.directionLeadRows.first { $0.id == "lead-open" }?.lead)
        let activeLead = try #require(model.directionLeadRows.first { $0.id == "lead-active" }?.lead)
        model.startPinEdit(for: openLead)
        model.pinDraft?.provider = "launcher.codex"

        #expect(await model.savePin() == nil)
        #expect(model.pinError == nil)
        #expect(model.pinBusyID == nil)
        #expect(model.pinDraft != nil)
        #expect(model.pinNotice == nil)

        #expect(await model.clearPin(for: activeLead) == nil)
        #expect(model.pinError == nil)
        #expect(model.pinBusyID == nil)
        #expect(model.pinNotice == nil)

        hub.on("PUT", "/api/v1/model-config/direction-pins/lead-open") { _ in throw URLError(.badServerResponse) }
        #expect(await model.savePin() == nil)
        let saveText = try #require(model.pinError)
        #expect(saveText == String(localized: "Can't reach the hub"))
        #expect(!saveText.contains("NSURLErrorDomain") && !saveText.contains("error -"))
        #expect(model.pinBusyID == nil)

        hub.on("DELETE", "/api/v1/model-config/direction-pins/lead-active") { _ in throw URLError(.badServerResponse) }
        #expect(await model.clearPin(for: activeLead) == nil)
        let clearText = try #require(model.pinError)
        #expect(clearText == String(localized: "Can't reach the hub"))
        #expect(!clearText.contains("NSURLErrorDomain") && !clearText.contains("error -"))
        #expect(model.pinBusyID == nil)
    }

    @Test func aStaleSavePinAnswerDoesNotWriteAfterAManagerChange() async throws {
        let hub = FakeHub()
        let gate = ModelSwitchAllRequestGate()
        hub.on("GET", "/api/v1/model-config/switch-sources", json: Self.sourcesJSON)
        hub.on("GET", "/api/v1/model-config/direction-pins", json: Self.pinsJSON)
        hub.on("GET", "/api/v1/model-config/conversation-picks", json: Self.picksJSON)
        hub.onAsync("PUT", "/api/v1/model-config/direction-pins/lead-open") { _ in
            await gate.pause()
            return Data(#"{"direction_id":"lead-open","provider":"launcher.codex","model":"gpt-5.5-codex"}"#.utf8)
        }
        let model = ModelSwitchAllModel(deps: .init(api: { hub.client }))
        await model.loadSources()
        await model.loadPinCounts()
        let openLead = try #require(model.directionLeadRows.first { $0.id == "lead-open" }?.lead)
        model.startPinEdit(for: openLead)
        model.pinDraft?.provider = "launcher.codex"
        let pending = Task { await model.savePin() }
        await gate.waitUntilEntered()
        let loadsBefore = hub.sent("GET", "/api/v1/model-config/direction-pins").count
        model.owner = .manager("another")
        await gate.release()
        #expect(await pending.value == nil)
        #expect(model.pinNotice == nil)
        #expect(model.pinDraft == nil)
        #expect(model.pinError == nil)
        #expect(model.pinBusyID == nil)
        #expect(hub.sent("GET", "/api/v1/model-config/direction-pins").count == loadsBefore)
    }

    @Test func aStaleClearPinAnswerDoesNotWriteAfterAManagerChange() async throws {
        let hub = FakeHub()
        let gate = ModelSwitchAllRequestGate()
        hub.on("GET", "/api/v1/model-config/switch-sources", json: Self.sourcesJSON)
        hub.on("GET", "/api/v1/model-config/direction-pins", json: Self.pinsJSON)
        hub.on("GET", "/api/v1/model-config/conversation-picks", json: Self.picksJSON)
        hub.onAsync("DELETE", "/api/v1/model-config/direction-pins/lead-active") { _ in
            await gate.pause()
            return Data(#"{"removed":true}"#.utf8)
        }
        let model = ModelSwitchAllModel(deps: .init(api: { hub.client }))
        await model.loadSources()
        await model.loadPinCounts()
        let activeLead = try #require(model.directionLeadRows.first { $0.id == "lead-active" }?.lead)
        let pending = Task { await model.clearPin(for: activeLead) }
        await gate.waitUntilEntered()
        let loadsBefore = hub.sent("GET", "/api/v1/model-config/direction-pins").count
        model.owner = .manager("another")
        await gate.release()
        #expect(await pending.value == nil)
        #expect(model.pinNotice == nil)
        #expect(model.pinError == nil)
        #expect(model.pinBusyID == nil)
        #expect(hub.sent("GET", "/api/v1/model-config/direction-pins").count == loadsBefore)
    }

    @Test func submitCancellationAndTransportFailureArePlainAndSilent() async throws {
        let hub = FakeHub()
        hub.on("GET", "/api/v1/model-config/switch-sources", json: Self.sourcesJSON)
        hub.on("POST", "/api/v1/model-config/switch-all") { _ in throw CancellationError() }
        let model = ModelSwitchAllModel(deps: .init(api: { hub.client }, revision: { "rev-1" }))
        await model.loadSources()
        model.pickSource("launcher.codex")
        #expect(await model.runPreview() == false)
        #expect(model.error == nil)
        #expect(model.busy == nil)

        hub.on("POST", "/api/v1/model-config/switch-all") { _ in throw URLError(.badServerResponse) }
        #expect(await model.runPreview() == false)
        let text = try #require(model.error)
        #expect(text == String(localized: "Can't reach the hub"))
        #expect(!text.contains("NSURLErrorDomain") && !text.contains("error -"))
        #expect(model.busy == nil)
    }

    @Test func undoCancellationAndTransportFailureArePlainAndSilent() async throws {
        let hub = FakeHub()
        var restoreStatus = 0
        hub.on("GET", "/api/v1/model-config/switch-sources", json: Self.sourcesJSON)
        hub.on("GET", "/api/v1/model-config/direction-pins", json: Self.pinsJSON)
        hub.on("GET", "/api/v1/model-config/conversation-picks", json: Self.picksJSON)
        hub.on("POST", "/api/v1/model-config/switch-all") { req in
            let decoded = try JSONDecoder().decode(ModelSwitchAllRequest.self, from: req.body ?? Data())
            let receipt = decoded.dryRun ? "" : #","undo_receipt":"rcpt-123""#
            return Data("""
            {
              "dry_run": \(decoded.dryRun),
              "applied": \(!decoded.dryRun),
              "revision": "rev-2",
              "target": {"provider": "launcher.codex", "provider_name": "Codex", "model": "gpt-5.5-codex"},
              "changes": [
                {
                  "kind": "default",
                  "id": "assistant",
                  "name": "Conversation defaults",
                  "before": {"provider": "launcher.claude", "model": "claude-opus-5-5"},
                  "after": {"provider": "launcher.codex", "model": "gpt-5.5-codex"}
                }
              ],
              "skipped": [],
              "conversations": []
              \(receipt)
            }
            """.utf8)
        }
        hub.on("POST", "/api/v1/model-config/overrides/restore") { _ in
            if restoreStatus == 1 { throw CancellationError() }
            if restoreStatus == 2 { throw URLError(.badServerResponse) }
            return Data(#"{"revision":"rev-3","restored":[],"counts":{"total":0,"by_root":{},"plugins":0}}"#.utf8)
        }
        let model = ModelSwitchAllModel(deps: .init(api: { hub.client }, revision: { "rev-1" }))
        await model.loadSources()
        model.pickSource("launcher.codex")
        #expect(await model.runPreview() == true)
        #expect(await model.runApply() == true)
        #expect(model.applied?.undoReceipt?.rawValue == "rcpt-123")

        restoreStatus = 1
        #expect(await model.runUndo() == false)
        #expect(model.undoError == nil)
        #expect(model.busy == nil)
        #expect(model.applied != nil)

        restoreStatus = 2
        #expect(await model.runUndo() == false)
        let text = try #require(model.undoError)
        #expect(text == String(localized: "Can't reach the hub"))
        #expect(!text.contains("NSURLErrorDomain") && !text.contains("error -"))
        #expect(model.busy == nil)
    }

    @Test func closingDuringAcrossSaveRestoresTheToggleAndClearsItsBusyOnAnswer() async {
        let hub = FakeHub()
        let gate = ModelSwitchAllRequestGate()
        var savedAcross = false
        hub.on("GET", "/api/v1/assistant") { _ in
            Data("""
            {"manager":"default","machine_id":"server","launcher":"claude","cwd":"/tmp","conversations":[],"follow_defaults_across_agents":\(savedAcross)}
            """.utf8)
        }
        hub.on("GET", "/api/v1/assistant/segments", json: #"{"enabled":false}"#)
        hub.onAsync("PUT", "/api/v1/assistant") { _ in
            await gate.pause()
            savedAcross = true
            return Data(#"{"manager":"default","machine_id":"server","launcher":"claude","cwd":"/tmp","conversations":[],"follow_defaults_across_agents":true}"#.utf8)
        }
        let model = ModelSwitchAllModel(deps: .init(api: { hub.client }))
        await model.loadAcross()
        #expect(model.across == .init(on: false, segments: false))
        let pending = Task { await model.setAcross(true) }
        await gate.waitUntilEntered()
        #expect(model.across == .init(on: true, segments: false))
        #expect(model.acrossBusy == true)
        model.close()
        #expect(model.across == .init(on: false, segments: false))
        #expect(model.acrossBusy == true)
        #expect(model.acrossError == nil)
        #expect(await model.setAcross(true) == false)
        #expect(hub.sent("PUT", "/api/v1/assistant").count == 1)
        await gate.release()
        #expect(await pending.value == true)
        #expect(model.acrossBusy == false)
        #expect(model.across == .init(on: true, segments: false))
        #expect(model.acrossError == nil)
    }

    @Test func closingDuringPinSaveClearsItsDraftAndKeepsBusyUntilTheAnswer() async throws {
        let hub = FakeHub()
        let gate = ModelSwitchAllRequestGate()
        var savedPin = false
        let savedPinsJSON = """
        {
          "pins": [
            {"direction_id": "lead-active", "provider": "launcher.claude", "model": "claude-opus-5-5", "effort": "high"},
            {"direction_id": "lead-retired", "provider": "launcher.codex", "model": "gpt-5.5-codex"},
            {"direction_id": "lead-open", "provider": "launcher.codex", "model": "gpt-5.5-codex"}
          ],
          "leads": [
            {"direction_id": "lead-active", "title": "Release readiness", "pinned": true},
            {"direction_id": "lead-open", "title": "Onboarding", "pinned": false}
          ]
        }
        """
        hub.on("GET", "/api/v1/model-config/switch-sources", json: Self.sourcesJSON)
        hub.on("GET", "/api/v1/model-config/direction-pins") { _ in
            Data((savedPin ? savedPinsJSON : Self.pinsJSON).utf8)
        }
        hub.on("GET", "/api/v1/model-config/conversation-picks", json: Self.picksJSON)
        hub.onAsync("PUT", "/api/v1/model-config/direction-pins/lead-open") { _ in
            await gate.pause()
            savedPin = true
            return Data(#"{"direction_id":"lead-open","provider":"launcher.codex","model":"gpt-5.5-codex"}"#.utf8)
        }
        let model = ModelSwitchAllModel(deps: .init(api: { hub.client }))
        await model.loadSources()
        await model.loadPinCounts()
        let openLead = try #require(model.directionLeadRows.first { $0.id == "lead-open" }?.lead)
        model.startPinEdit(for: openLead)
        model.pinDraft?.provider = "launcher.codex"
        let pending = Task { await model.savePin() }
        await gate.waitUntilEntered()
        let loadsBefore = hub.sent("GET", "/api/v1/model-config/direction-pins").count
        model.close()
        #expect(model.pinDraft == nil)
        #expect(model.pinNotice == nil)
        #expect(model.pinError == nil)
        #expect(model.pinBusyID == "lead-open")
        await gate.release()
        #expect(await pending.value == nil)
        #expect(model.pinBusyID == nil)
        #expect(model.pinNotice == nil)
        #expect(model.pinDraft == nil)
        #expect(model.pinError == nil)
        #expect(hub.sent("GET", "/api/v1/model-config/direction-pins").count == loadsBefore + 1)
        #expect(model.pinnedDirectionsCount == 2)
        #expect(model.directionLeadRows.first { $0.id == "lead-open" }?.pin != nil)
    }

    @Test func closingDuringPinClearKeepsBusyUntilTheAnswer() async throws {
        let hub = FakeHub()
        let gate = ModelSwitchAllRequestGate()
        var clearedPin = false
        let clearedPinsJSON = """
        {
          "pins": [
            {"direction_id": "lead-retired", "provider": "launcher.codex", "model": "gpt-5.5-codex"}
          ],
          "leads": [
            {"direction_id": "lead-active", "title": "Release readiness", "pinned": true},
            {"direction_id": "lead-open", "title": "Onboarding", "pinned": false}
          ]
        }
        """
        hub.on("GET", "/api/v1/model-config/switch-sources", json: Self.sourcesJSON)
        hub.on("GET", "/api/v1/model-config/direction-pins") { _ in
            Data((clearedPin ? clearedPinsJSON : Self.pinsJSON).utf8)
        }
        hub.on("GET", "/api/v1/model-config/conversation-picks", json: Self.picksJSON)
        hub.onAsync("DELETE", "/api/v1/model-config/direction-pins/lead-active") { _ in
            await gate.pause()
            clearedPin = true
            return Data(#"{"removed":true}"#.utf8)
        }
        let model = ModelSwitchAllModel(deps: .init(api: { hub.client }))
        await model.loadSources()
        await model.loadPinCounts()
        let activeLead = try #require(model.directionLeadRows.first { $0.id == "lead-active" }?.lead)
        let pending = Task { await model.clearPin(for: activeLead) }
        await gate.waitUntilEntered()
        model.close()
        #expect(model.pinNotice == nil)
        #expect(model.pinError == nil)
        #expect(model.pinBusyID == "lead-active")
        await gate.release()
        #expect(await pending.value == nil)
        #expect(model.pinBusyID == nil)
        #expect(model.pinNotice == nil)
        #expect(model.pinError == nil)
        #expect(model.pinnedDirectionsCount == 0)
        #expect(model.pinnedConversationsCount == 2)
        #expect(model.directionLeadRows.first { $0.id == "lead-active" }?.pin == nil)
    }

    @Test func aCommittedAcrossSaveAppliesEvenWhenTheTaskIsCancelled() async {
        let hub = FakeHub()
        let gate = ModelSwitchAllRequestGate()
        hub.on("GET", "/api/v1/assistant") { _ in
            Data(#"{"manager":"default","machine_id":"server","launcher":"claude","cwd":"/tmp","conversations":[],"follow_defaults_across_agents":false}"#.utf8)
        }
        hub.on("GET", "/api/v1/assistant/segments", json: #"{"enabled":false}"#)
        hub.onAsync("PUT", "/api/v1/assistant") { _ in
            await gate.pause()
            return Data(#"{"manager":"default","machine_id":"server","launcher":"claude","cwd":"/tmp","conversations":[],"follow_defaults_across_agents":true}"#.utf8)
        }
        let model = ModelSwitchAllModel(deps: .init(api: { hub.client }))
        await model.loadAcross()
        let pending = Task { await model.setAcross(true) }
        await gate.waitUntilEntered()
        pending.cancel()
        await gate.release()
        #expect(await pending.value == true)
        #expect(model.across == .init(on: true, segments: false))
        #expect(model.acrossBusy == false)
        #expect(model.acrossError == nil)
    }

    @Test func committedPinWritesApplyEvenWhenTheTaskIsCancelled() async throws {
        let hub = FakeHub()
        let saveGate = ModelSwitchAllRequestGate()
        let clearGate = ModelSwitchAllRequestGate()
        hub.on("GET", "/api/v1/model-config/switch-sources", json: Self.sourcesJSON)
        hub.on("GET", "/api/v1/model-config/direction-pins", json: Self.pinsJSON)
        hub.on("GET", "/api/v1/model-config/conversation-picks", json: Self.picksJSON)
        hub.onAsync("PUT", "/api/v1/model-config/direction-pins/lead-open") { _ in
            await saveGate.pause()
            return Data(#"{"direction_id":"lead-open","provider":"launcher.codex","model":"gpt-5.5-codex"}"#.utf8)
        }
        hub.onAsync("DELETE", "/api/v1/model-config/direction-pins/lead-active") { _ in
            await clearGate.pause()
            return Data(#"{"removed":true}"#.utf8)
        }
        let model = ModelSwitchAllModel(deps: .init(api: { hub.client }))
        await model.loadSources()
        await model.loadPinCounts()
        let openLead = try #require(model.directionLeadRows.first { $0.id == "lead-open" }?.lead)
        let activeLead = try #require(model.directionLeadRows.first { $0.id == "lead-active" }?.lead)
        model.startPinEdit(for: openLead)
        model.pinDraft?.provider = "launcher.codex"
        let save = Task { await model.savePin() }
        await saveGate.waitUntilEntered()
        save.cancel()
        await saveGate.release()
        let savedNotice = try #require(await save.value)
        #expect(savedNotice.contains("Onboarding"))
        #expect(model.pinDraft == nil)
        #expect(model.pinBusyID == nil)
        #expect(model.pinError == nil)
        #expect(model.pinnedDirectionsCount == 2)
        #expect(model.pinnedConversationsCount == 1)
        #expect(model.directionLeadRows.first { $0.id == "lead-open" }?.pin != nil)

        let clear = Task { await model.clearPin(for: activeLead) }
        await clearGate.waitUntilEntered()
        clear.cancel()
        await clearGate.release()
        let clearedNotice = try #require(await clear.value)
        #expect(clearedNotice.contains("Release readiness"))
        #expect(model.pinBusyID == nil)
        #expect(model.pinError == nil)
        #expect(model.pinnedDirectionsCount == 1)
        #expect(model.pinnedConversationsCount == 2)
        #expect(model.directionLeadRows.first { $0.id == "lead-active" }?.pin == nil)
        #expect(model.directionLeadRows.first { $0.id == "lead-open" }?.pin != nil)
    }

    @Test func pinCountsAndAcrossKeepOldValuesOnFailureAndDropStaleAnswers() async throws {
        let hub = FakeHub()
        hub.on("GET", "/api/v1/model-config/direction-pins", json: Self.pinsJSON)
        hub.on("GET", "/api/v1/model-config/conversation-picks", json: Self.picksJSON)
        hub.on("GET", "/api/v1/assistant") { _ in
            Data(#"{"manager":"default","machine_id":"server","launcher":"claude","cwd":"/tmp","conversations":[],"follow_defaults_across_agents":false}"#.utf8)
        }
        hub.on("GET", "/api/v1/assistant/segments", json: #"{"enabled":false}"#)
        let model = ModelSwitchAllModel(deps: .init(api: { hub.client }))
        await model.loadPinCounts()
        #expect(model.pinnedDirectionsCount == 1)
        #expect(model.pinnedConversationsCount == 1)
        await model.loadAcross()
        #expect(model.across == .init(on: false, segments: false))

        hub.on("GET", "/api/v1/model-config/direction-pins") { _ in throw URLError(.badServerResponse) }
        hub.on("GET", "/api/v1/model-config/conversation-picks") { _ in throw URLError(.badServerResponse) }
        hub.on("GET", "/api/v1/assistant") { _ in throw URLError(.badServerResponse) }
        await model.loadPinCounts()
        await model.loadAcross()
        #expect(model.pinnedDirectionsCount == 1)
        #expect(model.pinnedConversationsCount == 1)
        #expect(model.across == .init(on: false, segments: false))

        let acrossGate = ModelSwitchAllRequestGate()
        hub.onAsync("GET", "/api/v1/assistant") { _ in
            await acrossGate.pause()
            return Data(#"{"manager":"default","machine_id":"server","launcher":"claude","cwd":"/tmp","conversations":[],"follow_defaults_across_agents":true}"#.utf8)
        }
        let staleAcross = Task { await model.loadAcross() }
        await acrossGate.waitUntilEntered()
        model.owner = .manager("another")
        await acrossGate.release()
        await staleAcross.value
        #expect(model.across == nil)
        #expect(model.pins == nil)
        #expect(model.picks == nil)
        #expect(model.pinnedDirectionsCount == 0)
        #expect(model.pinnedConversationsCount == 0)
        #expect(model.directionLeadRows.isEmpty)

        let pinGate = ModelSwitchAllRequestGate()
        hub.onAsync("GET", "/api/v1/model-config/direction-pins") { _ in
            await pinGate.pause()
            return Data(Self.pinsJSON.utf8)
        }
        hub.on("GET", "/api/v1/model-config/conversation-picks", json: Self.picksJSON)
        let stalePins = Task { await model.loadPinCounts() }
        await pinGate.waitUntilEntered()
        model.owner = .manager("another2")
        await pinGate.release()
        await stalePins.value
        #expect(model.pins == nil)
        #expect(model.picks == nil)
        #expect(model.pinnedDirectionsCount == 0)
        #expect(model.pinnedConversationsCount == 0)
        #expect(model.directionLeadRows.isEmpty)
    }

    @Test func aStalePinCountReadDoesNotOverwriteASavedPin() async throws {
        let hub = FakeHub()
        let gate = ModelSwitchAllRequestGate()
        var calls = 0
        hub.on("GET", "/api/v1/model-config/switch-sources", json: Self.sourcesJSON)
        hub.onAsync("GET", "/api/v1/model-config/direction-pins") { _ in
            calls += 1
            if calls == 2 {
                await gate.pause()
                return Data(Self.pinsJSON.utf8)
            }
            if calls >= 3 {
                return Data("""
                {
                  "pins": [
                    {"direction_id": "lead-active", "provider": "launcher.claude", "model": "claude-opus-5-5", "effort": "high"},
                    {"direction_id": "lead-open", "provider": "launcher.codex", "model": "gpt-5.5-codex"}
                  ],
                  "leads": [
                    {"direction_id": "lead-active", "title": "Release readiness", "pinned": true},
                    {"direction_id": "lead-open", "title": "Onboarding", "pinned": false}
                  ]
                }
                """.utf8)
            }
            return Data(Self.pinsJSON.utf8)
        }
        hub.on("GET", "/api/v1/model-config/conversation-picks", json: Self.picksJSON)
        hub.on("PUT", "/api/v1/model-config/direction-pins/lead-open", json: #"{"direction_id":"lead-open","provider":"launcher.codex","model":"gpt-5.5-codex"}"#)
        let model = ModelSwitchAllModel(deps: .init(api: { hub.client }))
        await model.loadSources()
        await model.loadPinCounts()
        let openLead = try #require(model.directionLeadRows.first { $0.id == "lead-open" }?.lead)
        let stale = Task { await model.loadPinCounts() }
        await gate.waitUntilEntered()
        model.startPinEdit(for: openLead)
        model.pinDraft?.provider = "launcher.codex"
        #expect(await model.savePin() != nil)
        #expect(model.pinnedDirectionsCount == 2)
        #expect(model.directionLeadRows.first { $0.id == "lead-open" }?.pin != nil)
        await gate.release()
        await stale.value
        #expect(model.pinnedDirectionsCount == 2)
        #expect(model.pinnedConversationsCount == 1)
        #expect(model.directionLeadRows.first { $0.id == "lead-open" }?.pin != nil)
    }

    @Test func aReopenedAcrossReadBeforeCommitStillEndsSaved() async {
        let hub = FakeHub()
        let gate = ModelSwitchAllRequestGate()
        var savedAcross = false
        hub.on("GET", "/api/v1/assistant") { _ in
            Data("""
            {"manager":"default","machine_id":"server","launcher":"claude","cwd":"/tmp","conversations":[],"follow_defaults_across_agents":\(savedAcross)}
            """.utf8)
        }
        hub.on("GET", "/api/v1/assistant/segments", json: #"{"enabled":false}"#)
        hub.onAsync("PUT", "/api/v1/assistant") { _ in
            await gate.pause()
            savedAcross = true
            return Data(#"{"manager":"default","machine_id":"server","launcher":"claude","cwd":"/tmp","conversations":[],"follow_defaults_across_agents":true}"#.utf8)
        }
        let model = ModelSwitchAllModel(deps: .init(api: { hub.client }))
        await model.loadAcross()
        #expect(model.across == .init(on: false, segments: false))
        let pending = Task { await model.setAcross(true) }
        await gate.waitUntilEntered()
        model.close()
        await model.loadAcross()
        #expect(model.across == .init(on: false, segments: false))
        #expect(model.acrossBusy == true)
        await gate.release()
        #expect(await pending.value == true)
        #expect(model.across == .init(on: true, segments: false))
        #expect(model.acrossBusy == false)
        #expect(model.acrossError == nil)
    }

    @Test func aReopenedPinReadBeforeCommitStillEndsSaved() async throws {
        let hub = FakeHub()
        let gate = ModelSwitchAllRequestGate()
        var savedPin = false
        let savedPinsJSON = """
        {
          "pins": [
            {"direction_id": "lead-active", "provider": "launcher.claude", "model": "claude-opus-5-5", "effort": "high"},
            {"direction_id": "lead-retired", "provider": "launcher.codex", "model": "gpt-5.5-codex"},
            {"direction_id": "lead-open", "provider": "launcher.codex", "model": "gpt-5.5-codex"}
          ],
          "leads": [
            {"direction_id": "lead-active", "title": "Release readiness", "pinned": true},
            {"direction_id": "lead-open", "title": "Onboarding", "pinned": false}
          ]
        }
        """
        hub.on("GET", "/api/v1/model-config/switch-sources", json: Self.sourcesJSON)
        hub.on("GET", "/api/v1/model-config/direction-pins") { _ in
            Data((savedPin ? savedPinsJSON : Self.pinsJSON).utf8)
        }
        hub.on("GET", "/api/v1/model-config/conversation-picks", json: Self.picksJSON)
        hub.onAsync("PUT", "/api/v1/model-config/direction-pins/lead-open") { _ in
            await gate.pause()
            savedPin = true
            return Data(#"{"direction_id":"lead-open","provider":"launcher.codex","model":"gpt-5.5-codex"}"#.utf8)
        }
        let model = ModelSwitchAllModel(deps: .init(api: { hub.client }))
        await model.loadSources()
        await model.loadPinCounts()
        let openLead = try #require(model.directionLeadRows.first { $0.id == "lead-open" }?.lead)
        model.startPinEdit(for: openLead)
        model.pinDraft?.provider = "launcher.codex"
        let pending = Task { await model.savePin() }
        await gate.waitUntilEntered()
        model.close()
        await model.loadPinCounts()
        #expect(model.pinnedDirectionsCount == 1)
        #expect(model.directionLeadRows.first { $0.id == "lead-open" }?.pin == nil)
        await gate.release()
        #expect(await pending.value == nil)
        #expect(model.pinnedDirectionsCount == 2)
        #expect(model.pinnedConversationsCount == 1)
        #expect(model.directionLeadRows.first { $0.id == "lead-open" }?.pin != nil)
        #expect(model.pinDraft == nil)
        #expect(model.pinNotice == nil)
        #expect(model.pinError == nil)
        #expect(model.pinBusyID == nil)
    }

    @Test func pinRoutesReadIndependentlyAndKeepTheOtherRouteOnFailure() async throws {
        let hub = FakeHub()
        let newPinsJSON = """
        {
          "pins": [
            {"direction_id": "lead-active", "provider": "launcher.claude", "model": "claude-opus-5-5", "effort": "high"},
            {"direction_id": "lead-retired", "provider": "launcher.codex", "model": "gpt-5.5-codex"},
            {"direction_id": "lead-open", "provider": "launcher.codex", "model": "gpt-5.5-codex"}
          ],
          "leads": [
            {"direction_id": "lead-active", "title": "Release readiness", "pinned": true},
            {"direction_id": "lead-open", "title": "Onboarding", "pinned": false}
          ]
        }
        """
        let emptyPicksJSON = #"{"conversations":[],"routines":[]}"#
        var pinsMode = 0
        var picksMode = 0
        hub.on("GET", "/api/v1/model-config/direction-pins") { _ in
            if pinsMode == 1 { return Data(newPinsJSON.utf8) }
            if pinsMode == 2 { throw APIError(status: 500, message: "pins failed") }
            return Data(Self.pinsJSON.utf8)
        }
        hub.on("GET", "/api/v1/model-config/conversation-picks") { _ in
            if picksMode == 1 { throw APIError(status: 500, message: "picks failed") }
            if picksMode == 2 { return Data(emptyPicksJSON.utf8) }
            return Data(Self.picksJSON.utf8)
        }
        let model = ModelSwitchAllModel(deps: .init(api: { hub.client }))
        await model.loadPinCounts()
        #expect(model.pinnedDirectionsCount == 1)
        #expect(model.pinnedConversationsCount == 1)
        #expect(model.directionLeadRows.count == 2)

        pinsMode = 1
        picksMode = 1
        await model.loadPinCounts()
        #expect(model.pinnedDirectionsCount == 2)
        #expect(model.pinnedConversationsCount == 1)
        #expect(model.directionLeadRows.first { $0.id == "lead-open" }?.pin != nil)

        pinsMode = 2
        picksMode = 2
        await model.loadPinCounts()
        #expect(model.pinnedDirectionsCount == 2)
        #expect(model.pinnedConversationsCount == 0)
        #expect(model.directionLeadRows.first { $0.id == "lead-open" }?.pin != nil)
    }

    @Test func changingManagersClearsPinStateAndKeepsItClearedOnFailedRead() async throws {
        let hub = FakeHub()
        hub.on("GET", "/api/v1/model-config/switch-sources", json: Self.sourcesJSON)
        hub.on("GET", "/api/v1/model-config/direction-pins", json: Self.pinsJSON)
        hub.on("GET", "/api/v1/model-config/conversation-picks", json: Self.picksJSON)
        let model = ModelSwitchAllModel(deps: .init(api: { hub.client }))
        await model.loadSources()
        await model.loadPinCounts()
        #expect(model.pinnedDirectionsCount == 1)
        #expect(model.pinnedConversationsCount == 1)
        #expect(model.directionLeadRows.count == 2)

        model.owner = .manager("another")
        #expect(model.pins == nil)
        #expect(model.picks == nil)
        #expect(model.pinnedDirectionsCount == 0)
        #expect(model.pinnedConversationsCount == 0)
        #expect(model.directionLeadRows.isEmpty)

        hub.on("GET", "/api/v1/model-config/direction-pins") { _ in throw APIError(status: 500, message: "pins failed") }
        hub.on("GET", "/api/v1/model-config/conversation-picks") { _ in throw APIError(status: 500, message: "picks failed") }
        await model.loadPinCounts()
        #expect(model.pins == nil)
        #expect(model.picks == nil)
        #expect(model.pinnedDirectionsCount == 0)
        #expect(model.pinnedConversationsCount == 0)
        #expect(model.directionLeadRows.isEmpty)
    }

    @Test func closingDuringPostSaveReloadDoesNotShowTheOldSuccessNotice() async throws {
        let hub = FakeHub()
        let gate = ModelSwitchAllRequestGate()
        var savedPin = false
        var pinReads = 0
        let savedPinsJSON = """
        {
          "pins": [
            {"direction_id": "lead-active", "provider": "launcher.claude", "model": "claude-opus-5-5", "effort": "high"},
            {"direction_id": "lead-retired", "provider": "launcher.codex", "model": "gpt-5.5-codex"},
            {"direction_id": "lead-open", "provider": "launcher.codex", "model": "gpt-5.5-codex"}
          ],
          "leads": [
            {"direction_id": "lead-active", "title": "Release readiness", "pinned": true},
            {"direction_id": "lead-open", "title": "Onboarding", "pinned": false}
          ]
        }
        """
        hub.on("GET", "/api/v1/model-config/switch-sources", json: Self.sourcesJSON)
        hub.onAsync("GET", "/api/v1/model-config/direction-pins") { _ in
            pinReads += 1
            if pinReads == 2 { await gate.pause() }
            return Data((savedPin ? savedPinsJSON : Self.pinsJSON).utf8)
        }
        hub.on("GET", "/api/v1/model-config/conversation-picks", json: Self.picksJSON)
        hub.on("PUT", "/api/v1/model-config/direction-pins/lead-open") { _ in
            savedPin = true
            return Data(#"{"direction_id":"lead-open","provider":"launcher.codex","model":"gpt-5.5-codex"}"#.utf8)
        }
        let model = ModelSwitchAllModel(deps: .init(api: { hub.client }))
        await model.loadSources()
        await model.loadPinCounts()
        let openLead = try #require(model.directionLeadRows.first { $0.id == "lead-open" }?.lead)
        model.startPinEdit(for: openLead)
        model.pinDraft?.provider = "launcher.codex"
        let pending = Task { await model.savePin() }
        await gate.waitUntilEntered()
        model.close()
        #expect(model.pinNotice == nil)
        await gate.release()
        #expect(await pending.value == nil)
        #expect(model.pinNotice == nil)
        #expect(model.pinDraft == nil)
        #expect(model.pinBusyID == nil)
        #expect(model.pinError == nil)
        #expect(model.pinnedDirectionsCount == 2)
        #expect(model.directionLeadRows.first { $0.id == "lead-open" }?.pin != nil)
    }
}
