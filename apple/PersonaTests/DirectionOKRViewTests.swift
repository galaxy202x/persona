import Foundation
import PersonaWire
import TasksKernel
import TaskWorkspace
import Testing
@testable import Persona

/// Unit tests for the iOS Direction OKR read-only host integration (#41219):
/// authoritative scalar formatting (without client-side rate recomputation),
/// `ExtensionEvidenceView` reuse & whole-view atomic degradation, same-snapshot pagination,
/// drift detection, and strict identity reset across account / manager / direction switches.
@MainActor
struct DirectionOKRViewTests {
    private actor MockHTTP {
        struct Captured: Sendable {
            let method: String
            let url: URL
            let managerHeader: String?
        }

        private(set) var requests: [Captured] = []
        private var responses: [(Int, Data)] = []

        func enqueue(status: Int = 200, json: String) {
            responses.append((status, Data(json.utf8)))
        }

        func handle(_ request: URLRequest) -> (Data, HTTPURLResponse) {
            let url = request.url ?? URL(string: "https://hub.example")!
            requests.append(Captured(
                method: request.httpMethod ?? "GET",
                url: url,
                managerHeader: request.value(forHTTPHeaderField: "X-Persona-Manager")
            ))
            let (status, data) = responses.isEmpty
                ? (404, Data(#"{"code":"not_found"}"#.utf8))
                : responses.removeFirst()
            let response = HTTPURLResponse(url: url, statusCode: status, httpVersion: nil, headerFields: nil)!
            return (data, response)
        }

        nonisolated func makeTransport() -> TaskTransport {
            TaskTransport(baseURL: URL(string: "https://hub.example")!) { req in
                await self.handle(req)
            }
        }
    }

    @Test func formattingPreservesAuthoritativeServerValuesWithoutRecomputing() {
        #expect(DirectionOKRFormat.value(250, unit: "ms") == "250 ms")
        #expect(DirectionOKRFormat.value(92, unit: "%") == "92%")
        #expect(DirectionOKRFormat.signedDelta(-150, unit: "ms") == "−150 ms")
        #expect(DirectionOKRFormat.signedDelta(0, unit: "%") == "0%")
        #expect(DirectionOKRFormat.percent(0.87) == "87%")
        #expect(DirectionOKRFormat.percent(1.25) == "125%", "Server progress ratios over 100% are never clipped numerically")
        #expect(DirectionOKRFormat.clampedProgress(1.25) == 1.0, "Only the visual bar clamps to 1.0")
        #expect(DirectionOKRFormat.clampedProgress(-0.2) == 0.0)
        #expect(DirectionOKRFormat.percent(nil) == nil)
        #expect(DirectionOKRFormat.changeRate(-0.39) == "−39.0%")
        #expect(DirectionOKRFormat.changeRate(0.0) == "0%")
    }

    @Test func formattingHandlesExtremeFiniteDoublesWithoutTrapping() {
        // Large finite ratios exceeding Int.max must format safely without trapping on Int(_:).
        let hugePositive = DirectionOKRFormat.percent(1e20)
        #expect(hugePositive != nil)
        #expect(hugePositive?.hasSuffix("%") == true)
        #expect(hugePositive?.contains("−") == false && hugePositive?.hasPrefix("-") == false)

        let hugeNegative = DirectionOKRFormat.percent(-1e20)
        #expect(hugeNegative != nil)
        #expect(hugeNegative?.hasSuffix("%") == true)
        #expect(hugeNegative?.hasPrefix("-") == true || hugeNegative?.hasPrefix("−") == true)

        // Multiplying Double.greatestFiniteMagnitude by 100 overflows to infinity -> gracefully returns nil.
        #expect(DirectionOKRFormat.percent(.greatestFiniteMagnitude) == nil)
        #expect(DirectionOKRFormat.percent(-.greatestFiniteMagnitude) == nil)
        #expect(DirectionOKRFormat.percent(.nan) == nil)
        #expect(DirectionOKRFormat.percent(.infinity) == nil)

        // Small negative values that round to -0.0 must render as "0%", never "-0%".
        #expect(DirectionOKRFormat.percent(-0.0001) == "0%")
        #expect(DirectionOKRFormat.percent(-0.0) == "0%")
        #expect(DirectionOKRFormat.percent(0.0) == "0%")

        // Other formatters also guard against overflow and negative zero.
        #expect(DirectionOKRFormat.changeRate(.greatestFiniteMagnitude) == nil)
        #expect(DirectionOKRFormat.changeRate(-.greatestFiniteMagnitude) == nil)
        #expect(DirectionOKRFormat.value(-0.0, unit: "ms") == "0 ms")
        #expect(DirectionOKRFormat.value(-0.001, unit: "ms") == "0 ms")
        #expect(DirectionOKRFormat.clampedProgress(.greatestFiniteMagnitude) == 1.0)
        #expect(DirectionOKRFormat.clampedProgress(-.greatestFiniteMagnitude) == 0.0)
    }

    @Test func mainActorChipLookHelpersMapStatusesCleanly() {
        if case .tint = DirectionOKRFormat.targetStatusLook(.achieved) {
            // expected
        } else {
            Issue.record("Expected tinted look for achieved target status")
        }
        if case .neutral = DirectionOKRFormat.targetStatusLook(.notAchieved) {
            // expected
        } else {
            Issue.record("Expected neutral look for notAchieved target status")
        }
        if case .tint = DirectionOKRFormat.budgetStatusLook(.exceeded) {
            // expected
        } else {
            Issue.record("Expected tinted look for exceeded budget status")
        }
        if case .tint = DirectionOKRFormat.freshnessLook(freshness: .stale, trust: .provisional) {
            // expected
        } else {
            Issue.record("Expected tinted look for provisional/stale freshness")
        }
    }

    @Test func missingMeasurementDisplaysPlaceholderInsteadOfBaselineFallback() throws {
        let omittedJSON = #"""
        {
          "series": { "id": "s1", "metric_id": "m1", "env_fingerprint": "ios", "role": "primary" },
          "baseline": 640,
          "verified_self": 0,
          "verified_external": 0,
          "unverified": 0,
          "measurement_trust": "missing",
          "target_status": "no_measurement",
          "budget_status": "unknown",
          "change_significance": "observing",
          "attribution_status": "none",
          "freshness_state": "missing"
        }
        """#
        let omitted = try JSONDecoder().decode(DirectionOKRSeriesState.self, from: Data(omittedJSON.utf8))
        #expect(omitted.current == nil)
        #expect(omitted.netChange == nil)
        #expect(DirectionOKRFormat.currentValue(for: omitted, unit: "ms") == "—")
        #expect(DirectionOKRFormat.signedDelta(for: omitted, unit: "ms") == "—")
        #expect(DirectionOKRFormat.percent(for: omitted) == nil)
        #expect(DirectionOKRFormat.changeRate(for: omitted) == nil)
        #expect(DirectionOKRFormat.clampedProgress(for: omitted) == nil)

        let missingJSON = #"""
        {
          "series": { "id": "s1", "metric_id": "m1", "env_fingerprint": "ios", "role": "primary" },
          "baseline": 640,
          "current": 640,
          "net_change": 0,
          "verified_self": 0,
          "verified_external": 0,
          "unverified": 0,
          "progress_ratio": 0.5,
          "change_rate": 0.0,
          "measurement_trust": "missing",
          "target_status": "no_measurement",
          "budget_status": "unknown",
          "change_significance": "observing",
          "attribution_status": "none",
          "freshness_state": "missing"
        }
        """#
        let missing = try JSONDecoder().decode(DirectionOKRSeriesState.self, from: Data(missingJSON.utf8))
        #expect(DirectionOKRFormat.currentValue(for: missing, unit: "ms") == "—")
        #expect(DirectionOKRFormat.signedDelta(for: missing, unit: "ms") == "—")
        #expect(DirectionOKRFormat.percent(for: missing) == nil)
        #expect(DirectionOKRFormat.changeRate(for: missing) == nil)
        #expect(DirectionOKRFormat.clampedProgress(for: missing) == nil)

        // target_status == no_measurement also suppresses fallback current value even if trust differs.
        let noMeasurementJSON = missingJSON.replacingOccurrences(
            of: #""measurement_trust": "missing""#,
            with: #""measurement_trust": "provisional""#
        )
        let noMeasurement = try JSONDecoder().decode(DirectionOKRSeriesState.self, from: Data(noMeasurementJSON.utf8))
        #expect(DirectionOKRFormat.currentValue(for: noMeasurement, unit: "ms") == "—")
        #expect(DirectionOKRFormat.currentValue(for: nil, unit: "ms") == "—")

        // Definition-migration fallback without a backing observation also suppresses baseline/zero fallback.
        let migrationFallbackJSON = missingJSON
            .replacingOccurrences(of: #""measurement_trust": "missing""#, with: #""measurement_trust": "definition_changed""#)
            .replacingOccurrences(of: #""target_status": "no_measurement""#, with: #""target_status": "not_configured""#)
        let migrationFallback = try JSONDecoder().decode(DirectionOKRSeriesState.self, from: Data(migrationFallbackJSON.utf8))
        #expect(DirectionOKRFormat.currentValue(for: migrationFallback, unit: "ms") == "—")
        #expect(DirectionOKRFormat.signedDelta(for: migrationFallback, unit: "ms") == "—")

        // When a real measurement exists, current value and ratios render normally.
        let validJSON = missingJSON
            .replacingOccurrences(of: #""current": 640"#, with: #""current": 480"#)
            .replacingOccurrences(of: #""net_change": 0"#, with: #""net_change": -160"#)
            .replacingOccurrences(of: #""change_rate": 0.0"#, with: #""change_rate": -0.25"#)
            .replacingOccurrences(of: #""measurement_trust": "missing""#, with: #""measurement_trust": "trusted""#)
            .replacingOccurrences(of: #""target_status": "no_measurement""#, with: #""target_status": "not_achieved""#)
        let valid = try JSONDecoder().decode(DirectionOKRSeriesState.self, from: Data(validJSON.utf8))
        #expect(DirectionOKRFormat.currentValue(for: valid, unit: "ms") == "480 ms")
        #expect(DirectionOKRFormat.signedDelta(for: valid, unit: "ms") == "−160 ms")
        #expect(DirectionOKRFormat.percent(for: valid) == "50%")
        #expect(DirectionOKRFormat.changeRate(for: valid) == "−25.0%")
        #expect(DirectionOKRFormat.clampedProgress(for: valid) == 0.5)
    }

    @Test(arguments: [
        // current, target, unit, status, shown
        (99.86, 99.9, "%", "not_achieved", "99.86%"),
        (99.96, 100, "%", "not_achieved", "99.96%"),
        (1800.4, 1800, "ms", "not_achieved", "1,800.4 ms"),
        (4.996, 5, "h", "not_achieved", "4.996 h"),
        (0.004, 0, "%", "not_achieved", "0.004%"),
        (-0.0001, 0, "%", "not_achieved", "0%"),
        // Reached, or told apart already: as before.
        (99.92, 99.9, "%", "achieved", "99.9%"),
        (99.86, 99.9, "%", "incomparable", "99.9%"),
        (99.4, 99.9, "%", "not_achieved", "99.4%"),
        (1890, 1800, "ms", "not_achieved", "1,890 ms"),
        // One more decimal and no further: still the target's text.
        (99.996, 100, "%", "not_achieved", "100%"),
    ])
    func aValueShortOfItsTargetIsNotShownAsTheTarget(
        current: Double, target: Double, unit: String, status: String, shown: String
    ) throws {
        let json = """
        {"series": {"id": "s1"}, "current": \(current), "measurement_trust": "trusted", "target_status": "\(status)"}
        """
        let series = try JSONDecoder().decode(DirectionOKRSeriesState.self, from: Data(json.utf8))
        #expect(DirectionOKRFormat.currentValue(for: series, unit: unit, target: target) == shown)
        #expect(DirectionOKRFormat.currentValue(for: series, unit: unit) == DirectionOKRFormat.value(current, unit: unit))
    }

    @Test func validatedPresentationRendersThroughExistingExtensionEvidenceView() throws {
        let json = #"""
        {
          "direction_id": "dir-ios",
          "tenure_id": "ten-1",
          "controls": { "ui_visible": true },
          "controls_revision": 1,
          "metrics": [],
          "presentation": {
            "status": "active",
            "kind": "matrix_grid",
            "page": 1,
            "page_size": 10,
            "total_rows": 2,
            "has_more": false,
            "view": {
              "title": "Service Matrix",
              "fallback": "2 services healthy",
              "sections": [
                {
                  "title": "Service Matrix",
                  "items": [
                    {
                      "type": "matrix_grid",
                      "columns": 2,
                      "cells": [
                        { "label": "API", "tone": "positive" },
                        { "label": "OK", "tone": "positive" }
                      ]
                    }
                  ]
                }
              ]
            }
          }
        }
        """#
        let board = try JSONDecoder().decode(DirectionOKRBoard.self, from: Data(json.utf8))
        guard case .render(let safeView) = DirectionOKRPresentationValidator.evaluate(board.presentation) else {
            Issue.record("Expected active valid matrix_grid view to pass validator")
            return
        }
        // Reused read-only renderer preserves the validated matrix_grid section without stripping it.
        let evidenceDisplay = ExtensionEvidenceView.displayView(safeView)
        #expect(evidenceDisplay.sections.count == 1)
        #expect(evidenceDisplay.sections[0].items.count == 1)
        if case .matrixGrid(let matrix) = evidenceDisplay.sections[0].items[0] {
            #expect(matrix.cells.count == 2)
        } else {
            Issue.record("Expected ExtensionEvidenceView.displayView to keep matrix_grid component")
        }
    }

    @Test func unsupportedComponentDegradesWholeViewInsteadOfPartialEvidenceRender() throws {
        let json = #"""
        {
          "direction_id": "dir-ios",
          "tenure_id": "ten-1",
          "controls": { "ui_visible": true },
          "controls_revision": 1,
          "metrics": [],
          "presentation": {
            "status": "active",
            "kind": "table",
            "view": {
              "title": "Mixed",
              "fallback": "Authoritative plain text summary",
              "sections": [
                {
                  "items": [
                    { "type": "text", "text": "Header" },
                    { "type": "unsupported_future_widget" }
                  ]
                }
              ]
            }
          }
        }
        """#
        let board = try JSONDecoder().decode(DirectionOKRBoard.self, from: Data(json.utf8))
        #expect(
            DirectionOKRPresentationValidator.evaluate(board.presentation)
                == .fallbackText("Authoritative plain text summary", reason: .unsupportedComponent)
        )
    }

    @Test func hostStoreEnforcesDefaultCompactReadPinnedPagingDriftAndScopeReset() async throws {
        let mock = MockHTTP()
        let compactJSON = #"""
        {
          "direction_id": "dir-1",
          "tenure_id": "ten-1",
          "controls": { "ui_visible": true },
          "controls_revision": 1,
          "metrics": [
            {
              "metric": { "id": "k1", "direction_id": "dir-1", "title": "Crash-Free", "unit": "%", "direction": "higher_is_better", "definition_version": "v1" },
              "primary_series_id": "s1",
              "series": [
                {
                  "series": { "id": "s1", "metric_id": "k1", "env_fingerprint": "ios", "role": "primary" },
                  "baseline": 99.0, "current": 99.8, "net_change": 0.8,
                  "verified_self": 0.8, "verified_external": 0, "unverified": 0,
                  "progress_ratio": 0.8,
                  "measurement_trust": "trusted", "target_status": "not_achieved",
                  "budget_status": "not_configured", "change_significance": "confirmed_change",
                  "attribution_status": "verified_self", "freshness_state": "fresh"
                }
              ]
            }
          ]
        }
        """#
        let page1JSON = #"""
        {
          "direction_id": "dir-1", "tenure_id": "ten-1",
          "controls": { "ui_visible": true }, "controls_revision": 1, "metrics": [],
          "presentation": {
            "status": "active", "layout_revision": 1, "observation_id": "obs-10", "fact_digest": "d-10",
            "kind": "table", "page": 1, "page_size": 10, "total_rows": 20, "has_more": true,
            "view": { "fallback": "Page 1 text", "sections": [{ "items": [{ "type": "text", "text": "Row 1" }] }] }
          }
        }
        """#
        let driftedPage2JSON = #"""
        {
          "direction_id": "dir-1", "tenure_id": "ten-1",
          "controls": { "ui_visible": true }, "controls_revision": 1, "metrics": [],
          "presentation": {
            "status": "active", "layout_revision": 2, "observation_id": "obs-10", "fact_digest": "d-10",
            "kind": "table", "page": 2, "page_size": 10, "total_rows": 20, "has_more": false,
            "view": { "fallback": "Page 2 text", "sections": [{ "items": [{ "type": "text", "text": "Row 11" }] }] }
          }
        }
        """#
        await mock.enqueue(json: compactJSON)
        await mock.enqueue(json: page1JSON)
        await mock.enqueue(json: driftedPage2JSON)

        let client = TaskWorkspaceClient(transport: mock.makeTransport(), manager: TaskManagerID("assistant"))
        let store = DirectionOKRStore()
        let scope1 = DirectionOKRScope(
            accountID: "hub-a|tok-1",
            manager: TaskManagerID("assistant"),
            directionID: ConversationID("dir-1")
        )
        store.setScope(scope1, client: client)

        await store.loadBoard()
        #expect(store.board.value?.metrics.first?.primarySeries?.progressRatio == 0.8)
        #expect(!store.presentationExpanded)

        await store.togglePresentation()
        #expect(store.presentationExpanded)
        #expect(store.anchor?.observationID == "obs-10")

        await store.goToPage(2)
        #expect(store.drift == .layoutChanged)
        #expect(store.presentation?.page == 1)

        // Switching account clears all cached OKR state synchronously.
        let scope2 = DirectionOKRScope(
            accountID: "hub-b|tok-2",
            manager: TaskManagerID("assistant"),
            directionID: ConversationID("dir-1")
        )
        store.setScope(scope2, client: client)
        #expect(store.board.value == nil)
        #expect(!store.presentationExpanded)
        #expect(store.presentation == nil)
        #expect(store.drift == nil)
        #expect(store.anchor == nil)

        let requests = await mock.requests
        #expect(requests.count == 3)
        #expect(requests[0].url.query == nil)
        #expect(requests[1].url.query?.contains("presentation=view") == true)
        #expect(requests[2].url.query?.contains("observation_id=obs-10") == true)
    }

    @Test func sessionAccountFingerprintChangesWhenHubOrTokenChanges() async {
        let mock = MockHTTP()
        await mock.enqueue(json: #"{"default":"assistant","managers":[{"id":"assistant","online":true,"tasks_contracts_v1":true,"module_features":["modules","module.task-workspace"]}]}"#)
        await mock.enqueue(json: #"{"tasks":[],"counts":{"open":0,"closed":0,"needs_you":0}}"#)

        let session = TasksKernelSession(kept: .forTests())
        session.configure(.init(makeTransport: { _ in mock.makeTransport() }, toast: { _ in }))

        let scopeA = TasksKernelScopeKey(
            group: "",
            hubURL: "https://hub-a.example",
            tokenFingerprint: "tok-a",
            scope: .manager(TaskManagerID("assistant"))
        )
        await session.activate(
            scopeKey: scopeA,
            helloFeatures: ["tasks_contracts_v1", "modules", "module.task-workspace"]
        )
        #expect(session.accountScopeFingerprint == "|https://hub-a.example|tok-a")
        #expect(session.makeTaskWorkspaceClient(for: TaskManagerID("assistant")) != nil)

        await session.teardown()
        #expect(session.accountScopeFingerprint == nil)
        #expect(session.makeTaskWorkspaceClient(for: TaskManagerID("assistant")) == nil)
    }
}
