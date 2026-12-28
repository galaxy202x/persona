import CoreTransferable
import Foundation
import Testing
@testable import Persona
import PersonaWire

/// Permanent host-owned Health read-only history & export tests (#41753, part of #38391).
@MainActor
struct HealthReadOnlyHistoryTests {
    @Test func queryParametersNormalizeCursorLimitAndSampleTypes() {
        let intake = HealthHistory.queryParameters(
            for: .intake,
            query: .init(after: " 0 ", limit: 5000, types: ["steps", "sleep"])
        )
        #expect(intake == ["space": "health", "limit": "1000"])

        let lowLimit = HealthHistory.queryParameters(
            for: .strength,
            query: .init(after: "42", limit: 0, types: ["steps"])
        )
        #expect(lowLimit == ["space": "health", "after": "42", "limit": "1"])

        let invalidCursor = HealthHistory.queryParameters(
            for: .samples,
            query: .init(after: "-5", limit: 50, types: [" steps ", "", "heart_rate"])
        )
        #expect(invalidCursor == ["space": "health", "limit": "50", "types": "steps,heart_rate"])

        let manyTypes = (0..<250).map { "type_\($0)" }
        let capped = HealthHistory.queryParameters(for: .samples, query: .init(types: manyTypes))
        #expect(capped["types"]?.split(separator: ",").count == HealthHistory.maxSampleTypes)
    }

    @Test func effectiveManagerEnforcesStrictDefaultIsolation() {
        #expect(HealthHistory.effectiveManager(manager: nil, defaultManager: "mgr-default") == nil)
        #expect(HealthHistory.effectiveManager(manager: "   ", defaultManager: "mgr-default") == nil)
        #expect(HealthHistory.effectiveManager(manager: "mgr-default", defaultManager: "mgr-default") == nil)
        #expect(HealthHistory.effectiveManager(manager: "mgr-other", defaultManager: "mgr-default") == "mgr-other")
        #expect(HealthHistory.effectiveManager(manager: "mgr-other", defaultManager: nil) == "mgr-other")
    }

    @Test func parseExportFilenameSanitizesUntrustedHeaders() {
        #expect(HealthHistory.parseExportFilename(
            contentDisposition: #"attachment; filename="health-intake-2026.ndjson""#,
            dataset: .intake
        ) == "health-intake-2026.ndjson")
        #expect(HealthHistory.parseExportFilename(
            contentDisposition: "attachment; filename=custom-strength.ndjson; size=42",
            dataset: .strength
        ) == "custom-strength.ndjson")
        #expect(HealthHistory.parseExportFilename(
            contentDisposition: #"attachment; filename="../secret.ndjson""#,
            dataset: .samples
        ) == "health-samples-history.ndjson")
        #expect(HealthHistory.parseExportFilename(
            contentDisposition: #"attachment; filename="nested/path.ndjson""#,
            dataset: .intake
        ) == "health-intake-history.ndjson")
        #expect(HealthHistory.parseExportFilename(
            contentDisposition: "attachment; filename=\"bad\u{0000}name.ndjson\"",
            dataset: .intake
        ) == "health-intake-history.ndjson")
        #expect(HealthHistory.parseExportFilename(contentDisposition: nil, dataset: .strength) == "health-strength-history.ndjson")
    }

    @Test func apiClientReadsAllDatasetsWithStrictDefaultManagerIsolation() async throws {
        let hub = FakeHub()
        hub.on("GET", "/api/v1/assistant/health/history/intake") { req in
            #expect(req.query["space"] == "health")
            #expect(req.headers[APIClient.managerHeader] == nil)
            return Data(#"""
                {"changes":[{"id":"w1","kind":"water","amount":300,"at":"2026-12-24T08:00:00Z","note":"morning","seq":10,"created_at":"2026-12-24T08:00:00Z"}],
                 "next":"10","has_more":true}
                """#.utf8)
        }
        hub.on("GET", "/api/v1/assistant/health/history/strength") { req in
            #expect(req.query["space"] == "health")
            #expect(req.headers[APIClient.managerHeader] == nil)
            return Data(#"""
                {"changes":[{"id":"s1","exercise":"bench","exercise_name":"Bench Press","weight":80,"reps":8,"warmup":false,"at":"2026-12-24T09:00:00Z","seq":20,"created_at":"2026-12-24T09:00:00Z"}],
                 "next":"20","has_more":false}
                """#.utf8)
        }
        hub.on("GET", "/api/v1/assistant/health/history/samples") { req in
            #expect(req.query["space"] == "health")
            #expect(req.query["types"] == "steps")
            #expect(req.headers[APIClient.managerHeader] == "mgr-explicit")
            return Data(#"""
                {"changes":[{"seq":30,"op":"upsert","uuid":"u1","revision":1,"type":"step_count","value":6400,"unit":"count","source_bundle_id":"com.apple.health","source_name":"Apple Watch","source_version":"11.0","generation":1}],
                 "next":"30","has_more":false,"high_water":"30"}
                """#.utf8)
        }

        // Even when the base client is scoped to a secondary assistant manager, default Health history omits X-Persona-Manager.
        let secondaryClient = hub.client.showing("mgr-secondary").manager("mgr-secondary")
        let intakePage = try await secondaryClient.healthIntakeHistory()
        #expect(intakePage.changes.count == 1)
        #expect(intakePage.changes[0].kind == "water")
        #expect(intakePage.next == "10")
        #expect(intakePage.hasMore == true)

        let strengthPage = try await secondaryClient.healthStrengthHistory()
        #expect(strengthPage.changes.first?.exerciseName == "Bench Press")
        #expect(strengthPage.hasMore == false)

        let samplePage = try await secondaryClient.healthSamplesHistory(
            query: .init(types: ["steps"], manager: "mgr-explicit", defaultManager: "mgr-default")
        )
        #expect(samplePage.changes.first?.uuid == "u1")
        #expect(samplePage.highWater == "30")
    }

    @Test func apiClientExportsNDJSONWithHeaderFilenameAndLineCount() async throws {
        let hub = FakeHub()
        let ndjson = """
        {"id":"w1","kind":"water","amount":250,"seq":1}
        {"id":"w2","kind":"protein","amount":30,"seq":2}

        """
        hub.on("GET", "/api/v1/assistant/health/history/intake/export") { req in
            #expect(req.query["space"] == "health")
            #expect(req.headers[APIClient.managerHeader] == nil)
            return Data(ndjson.utf8)
        }

        var client = hub.client.showing("mgr-secondary")
        client.transportResponseHeaders = { path, _ in
            path == "/api/v1/assistant/health/history/intake/export"
                ? ["Content-Disposition": #"attachment; filename="health-intake-export.ndjson""#]
                : [:]
        }
        let tempDir = FileManager.default.temporaryDirectory
            .appending(path: "health-export-test-\(UUID().uuidString)", directoryHint: .isDirectory)
        defer { try? FileManager.default.removeItem(at: tempDir) }

        let exported = try await client.exportHealthHistory(.intake, toDirectory: tempDir)
        #expect(exported.dataset == .intake)
        #expect(exported.filename == "health-intake-export.ndjson")
        #expect(exported.fileURL.lastPathComponent == "health-intake-export.ndjson")
        #expect(exported.recordCount == 2)
        #expect(exported.byteCount == Int64(ndjson.utf8.count))
        #expect(try Data(contentsOf: exported.fileURL) == Data(ndjson.utf8))
    }

    @Test func ndjsonLineCounterStreamsChunksWithoutStringBuffering() {
        let payload = "{\"a\":1}\r\n   \n\t\r\n{\"b\":\"水\"}\n{\"c\":3}"
        let bytes = Array(payload.utf8)
        var counter = HealthHistory.NDJSONLineCounter()
        // Feed 3-byte chunks to split CRLF and multi-byte UTF-8 sequences across boundaries.
        var idx = 0
        while idx < bytes.count {
            let end = min(bytes.count, idx + 3)
            counter.consume(bytes[idx..<end])
            idx = end
        }
        #expect(counter.finish() == 3)
        #expect(HealthHistory.countNDJSONLines(Data(bytes)) == 3)
        #expect(HealthHistory.countNDJSONLines(Data()) == 0)
        #expect(HealthHistory.countNDJSONLines(Data(" \r\n\t\n ".utf8)) == 0)
    }

    @Test func historyModelPaginatesDeduplicatesAndLoadsReadOnlyCompanions() async throws {
        let hub = FakeHub()
        hub.on("GET", "/api/v1/assistant/health/history/intake") { req in
            #expect(req.headers[APIClient.managerHeader] == nil)
            if req.query["after"] == "2" {
                return Data(#"""
                    {"changes":[
                      {"id":"w2","kind":"water","amount":300,"at":"2026-12-24T09:00:00Z","note":"","seq":2,"created_at":"2026-12-24T09:00:00Z"},
                      {"id":"w3","kind":"protein","amount":25,"at":"2026-12-24T10:00:00Z","note":"shake","seq":3,"created_at":"2026-12-24T10:00:00Z"}
                    ],"next":"3","has_more":false}
                    """#.utf8)
            }
            return Data(#"""
                {"changes":[
                  {"id":"w1","kind":"water","amount":250,"at":"2026-12-24T08:00:00Z","note":"","seq":1,"created_at":"2026-12-24T08:00:00Z"},
                  {"id":"w2","kind":"water","amount":300,"at":"2026-12-24T09:00:00Z","note":"","seq":2,"created_at":"2026-12-24T09:00:00Z"}
                ],"next":"2","has_more":true}
                """#.utf8)
        }
        hub.on("GET", "/api/v1/machines/m1/health/reports") { req in
            #expect(req.headers[APIClient.managerHeader] == nil)
            return Data(#"""
                {"reports":[{"name":"checkup.pdf","title":"Annual Checkup","record_path":"/h/reports/checkup.md","size":1024,"modified_at":"2026-12-20T08:00:00Z"}]}
                """#.utf8)
        }
        hub.on("GET", "/api/v1/machines/m1/file") { req in
            #expect(req.query["path"] == "/h/reports/checkup.md")
            #expect(req.headers[APIClient.managerHeader] == nil)
            return Data(#"""
                {"path":"/h/reports/checkup.md","name":"checkup.md","size":24,"mime":"text/markdown","text":"All labs within range.","truncated":false,"is_dir":false}
                """#.utf8)
        }
        hub.on("GET", "/api/v1/assistant/memory") { req in
            #expect(req.query["space"] == "health")
            #expect(req.headers[APIClient.managerHeader] == nil)
            return Data(#"""
                {"files":[
                  {"name":"MEMORY.md","content":"- [Allergies](allergies.md)"},
                  {"name":"allergies.md","content":"---\ntitle: Allergies\ntype: user\n---\nPeanuts"}
                ]}
                """#.utf8)
        }

        let secondaryClient = hub.client.showing("mgr-secondary")
        let model = HealthReadOnlyHistoryModel(deps: .init(
            api: { secondaryClient },
            isDemo: { false },
            hubGroup: { "home" },
            healthMachineID: { "m1" },
            defaultManagerID: { "mgr-default" }
        ))

        await model.loadInitial(includeCompanions: true)
        #expect(model.currentState.intakeRows.map(\.id) == ["w1", "w2"])
        #expect(model.currentState.hasMore == true)
        #expect(model.reports.map(\.title) == ["Annual Checkup"])
        #expect(model.memoryEntries.map(\.title) == ["Allergies"])

        await model.loadMore()
        #expect(model.currentState.intakeRows.map(\.id) == ["w1", "w2", "w3"])
        #expect(model.currentState.hasMore == false)

        if let report = model.reports.first {
            await model.loadReportSummary(report)
            #expect(model.reportPreviews[report.id] == "All labs within range.")
        }
    }

    @Test func historyModelDropsStaleResponseWhenScopeChanges() async {
        let hubA = FakeHub(url: "https://hub-a.invalid")
        let hubB = FakeHub(url: "https://hub-b.invalid")
        hubA.onAsync("GET", "/api/v1/assistant/health/history/intake") { _ in
            try? await Task.sleep(for: .milliseconds(60))
            return Data(#"{"changes":[{"id":"a1","kind":"water","amount":100,"at":"2026-12-24T08:00:00Z","note":"","seq":1,"created_at":"2026-12-24T08:00:00Z"}],"next":"1","has_more":false}"#.utf8)
        }
        hubB.on("GET", "/api/v1/assistant/health/history/intake") { _ in
            Data(#"{"changes":[{"id":"b1","kind":"protein","amount":40,"at":"2026-12-24T09:00:00Z","note":"","seq":5,"created_at":"2026-12-24T09:00:00Z"}],"next":"5","has_more":false}"#.utf8)
        }

        var currentGroup = "group-a"
        var currentClient = hubA.client
        let model = HealthReadOnlyHistoryModel(deps: .init(
            api: { currentClient },
            isDemo: { false },
            hubGroup: { currentGroup },
            healthMachineID: { "m1" },
            defaultManagerID: { nil }
        ))

        let first = Task { await model.loadInitial(includeCompanions: false) }
        try? await Task.sleep(for: .milliseconds(15))
        currentGroup = "group-b"
        currentClient = hubB.client
        await model.loadInitial(includeCompanions: false)
        await first.value

        #expect(model.currentState.intakeRows.map(\.id) == ["b1"])
    }

    @Test func historyModelResetsAllDatasetsAndDropsStaleInFlightWhenDefaultManagerChanges() async {
        let hub = FakeHub()
        var currentDefault = "mgr-a"
        var slowStrengthInFlight = false
        hub.onAsync("GET", "/api/v1/assistant/health/history/intake") { req in
            #expect(req.headers[APIClient.managerHeader] == nil)
            let rowID = currentDefault == "mgr-a" ? "a-intake" : "b-intake"
            return Data(#"{"changes":[{"id":"\#(rowID)","kind":"water","amount":200,"at":"2026-12-24T08:00:00Z","note":"","seq":1,"created_at":"2026-12-24T08:00:00Z"}],"next":"1","has_more":false}"#.utf8)
        }
        hub.onAsync("GET", "/api/v1/assistant/health/history/strength") { req in
            #expect(req.headers[APIClient.managerHeader] == nil)
            if slowStrengthInFlight {
                try? await Task.sleep(for: .milliseconds(60))
                return Data(#"{"changes":[{"id":"a-late-strength","exercise":"squat","exercise_name":"Squat","weight":100,"reps":5,"warmup":false,"at":"2026-12-24T08:00:00Z","seq":2,"created_at":"2026-12-24T08:00:00Z"}],"next":"2","has_more":false}"#.utf8)
            }
            let rowID = currentDefault == "mgr-a" ? "a-strength" : "b-strength"
            return Data(#"{"changes":[{"id":"\#(rowID)","exercise":"bench","exercise_name":"Bench","weight":80,"reps":8,"warmup":false,"at":"2026-12-24T08:00:00Z","seq":1,"created_at":"2026-12-24T08:00:00Z"}],"next":"1","has_more":false}"#.utf8)
        }
        hub.on("GET", "/api/v1/machines/m1/health/reports") { req in
            #expect(req.headers[APIClient.managerHeader] == nil)
            if currentDefault == "mgr-a" {
                return Data(#"{"reports":[{"name":"a.pdf","title":"Report A","record_path":"/h/a.md","size":10,"modified_at":"2026-12-20T08:00:00Z"}]}"#.utf8)
            }
            return Data(#"{"reports":[]}"#.utf8)
        }
        hub.on("GET", "/api/v1/machines/m1/file") { req in
            #expect(req.headers[APIClient.managerHeader] == nil)
            return Data(#"{"path":"/h/a.md","name":"a.md","size":8,"mime":"text/markdown","text":"Summary A","truncated":false,"is_dir":false}"#.utf8)
        }
        hub.on("GET", "/api/v1/assistant/memory") { req in
            #expect(req.headers[APIClient.managerHeader] == nil)
            if currentDefault == "mgr-a" {
                return Data(#"{"files":[{"name":"MEMORY.md","content":"- [Mem A](a.md)"},{"name":"a.md","content":"---\ntitle: Mem A\n---\nBody A"}]}"#.utf8)
            }
            return Data(#"{"files":[]}"#.utf8)
        }

        let model = HealthReadOnlyHistoryModel(deps: .init(
            api: { hub.client },
            isDemo: { false },
            hubGroup: { "home" },
            healthMachineID: { "m1" },
            defaultManagerID: { currentDefault }
        ))

        let scopeA = model.currentScopeKey()
        await model.loadInitial(includeCompanions: true)
        await model.loadDataset(.strength, append: false)
        if let reportA = model.reports.first {
            await model.loadReportSummary(reportA)
        }
        #expect(model.state(for: .intake).intakeRows.map(\.id) == ["a-intake"])
        #expect(model.state(for: .strength).strengthRows.map(\.id) == ["a-strength"])
        #expect(model.reportPreviews.values.contains("Summary A"))
        #expect(model.memoryEntries.map(\.title) == ["Mem A"])

        // Start a slow strength request under mgr-a, then replace default manager with mgr-b.
        slowStrengthInFlight = true
        let lateStrength = Task { await model.loadDataset(.strength, append: false) }
        try? await Task.sleep(for: .milliseconds(15))

        currentDefault = "mgr-b"
        #expect(model.currentScopeKey() != scopeA)
        // The old in-flight request keeps sleeping; a fresh reload for the new default does not wait on that flag.
        slowStrengthInFlight = false
        await model.loadInitial(includeCompanions: true)
        await lateStrength.value

        #expect(model.state(for: .intake).intakeRows.map(\.id) == ["b-intake"])
        // Strength had been loaded (an expanded macOS group) before the switch: scope reset clears it and
        // `loadInitial` reloads it for the new default instead of leaving the section empty.
        #expect(model.state(for: .strength).strengthRows.map(\.id) == ["b-strength"])
        #expect(model.state(for: .strength).loaded == true)
        #expect(model.reports.isEmpty)
        #expect(model.reportPreviews.isEmpty)
        #expect(model.memoryEntries.isEmpty)
    }

    @Test func historyModelReloadsExpandedStrengthAndSamplesAfterDefaultManagerChange() async {
        let hub = FakeHub()
        var currentDefault = "mgr-a"
        func strengthRow(_ id: String) -> Data {
            Data(#"{"changes":[{"id":"\#(id)","exercise":"bench","exercise_name":"Bench","weight":80,"reps":8,"warmup":false,"at":"2026-12-24T09:00:00Z","seq":1,"created_at":"2026-12-24T09:00:00Z"}],"next":"1","has_more":false}"#.utf8)
        }
        func sampleRow(_ id: String) -> Data {
            Data(#"{"changes":[{"seq":1,"op":"upsert","uuid":"\#(id)","revision":1,"type":"step_count","value":1,"unit":"count","source_bundle_id":"x","source_name":"x","source_version":"1","generation":1}],"next":"1","has_more":false}"#.utf8)
        }
        hub.on("GET", "/api/v1/assistant/health/history/intake") { _ in
            Data(#"{"changes":[{"id":"\#(currentDefault)-intake","kind":"water","amount":1,"at":"2026-12-24T08:00:00Z","note":"","seq":1,"created_at":"2026-12-24T08:00:00Z"}],"next":"1","has_more":false}"#.utf8)
        }
        hub.on("GET", "/api/v1/assistant/health/history/strength") { _ in
            strengthRow("\(currentDefault)-strength")
        }
        hub.on("GET", "/api/v1/assistant/health/history/samples") { _ in
            sampleRow("\(currentDefault)-samples")
        }

        let model = HealthReadOnlyHistoryModel(deps: .init(
            api: { hub.client },
            isDemo: { false },
            hubGroup: { "home" },
            healthMachineID: { "m1" },
            defaultManagerID: { currentDefault }
        ))

        // macOS expands Strength and Samples (each section loads on expand); Intake is the selected dataset.
        await model.loadInitial(includeCompanions: false)
        await model.loadDataset(.strength, append: false)
        await model.loadDataset(.samples, append: false)
        let strengthCallsA = hub.sent("GET", "/api/v1/assistant/health/history/strength").count
        let samplesCallsA = hub.sent("GET", "/api/v1/assistant/health/history/samples").count
        #expect(strengthCallsA == 1 && samplesCallsA == 1)

        currentDefault = "mgr-b"
        await model.loadInitial(includeCompanions: false)

        // Both expanded groups are reloaded for the new default manager.
        #expect(hub.sent("GET", "/api/v1/assistant/health/history/strength").count == strengthCallsA + 1)
        #expect(hub.sent("GET", "/api/v1/assistant/health/history/samples").count == samplesCallsA + 1)
        #expect(model.state(for: .strength).strengthRows.map(\.id) == ["mgr-b-strength"])
        #expect(model.state(for: .samples).sampleRows.map(\.uuid) == ["mgr-b-samples"])
        #expect(model.state(for: .strength).loaded == true)
        #expect(model.state(for: .samples).loaded == true)
    }

    @Test func retryTargetsExplicitDatasetWithoutReloadingSelectedDataset() async {
        let hub = FakeHub()
        var intakeCalls = 0
        var strengthAttempts = 0
        var samplePage2Attempts = 0
        hub.on("GET", "/api/v1/assistant/health/history/intake") { _ in
            intakeCalls += 1
            return Data(#"{"changes":[{"id":"i1","kind":"water","amount":250,"at":"2026-12-24T08:00:00Z","note":"","seq":1,"created_at":"2026-12-24T08:00:00Z"}],"next":"1","has_more":false}"#.utf8)
        }
        hub.on("GET", "/api/v1/assistant/health/history/strength") { _ in
            strengthAttempts += 1
            if strengthAttempts == 1 {
                throw APIError(status: 503, message: "temporary failure")
            }
            return Data(#"{"changes":[{"id":"s1","exercise":"deadlift","exercise_name":"Deadlift","weight":120,"reps":5,"warmup":false,"at":"2026-12-24T09:00:00Z","seq":1,"created_at":"2026-12-24T09:00:00Z"}],"next":"1","has_more":false}"#.utf8)
        }
        hub.on("GET", "/api/v1/assistant/health/history/samples") { req in
            if req.query["after"] == "1" {
                samplePage2Attempts += 1
                if samplePage2Attempts == 1 {
                    throw APIError(status: 503, message: "page 2 failed")
                }
                return Data(#"{"changes":[{"seq":2,"op":"upsert","uuid":"u2","revision":1,"type":"step_count","value":200,"unit":"count","source_bundle_id":"com.apple.health","source_name":"Watch","source_version":"11.0","generation":1}],"next":"2","has_more":false}"#.utf8)
            }
            return Data(#"{"changes":[{"seq":1,"op":"upsert","uuid":"u1","revision":1,"type":"step_count","value":100,"unit":"count","source_bundle_id":"com.apple.health","source_name":"Watch","source_version":"11.0","generation":1}],"next":"1","has_more":true}"#.utf8)
        }

        let model = HealthReadOnlyHistoryModel(deps: .init(
            api: { hub.client },
            isDemo: { false },
            hubGroup: { "home" },
            healthMachineID: { "m1" },
            defaultManagerID: { "mgr-default" }
        ))

        await model.loadInitial(includeCompanions: false)
        #expect(model.dataset == .intake)
        #expect(intakeCalls == 1)

        // Initial load failure on Strength -> retry(for: .strength) retries Strength, not Intake.
        await model.loadDataset(.strength, append: false)
        #expect(model.state(for: .strength).error != nil)
        await model.retry(for: .strength)
        #expect(model.state(for: .strength).error == nil)
        #expect(model.state(for: .strength).strengthRows.map(\.id) == ["s1"])
        #expect(intakeCalls == 1)

        // Pagination failure on Samples -> retry(for: .samples) retries page 2, not Intake.
        await model.loadDataset(.samples, append: false)
        await model.loadMore(for: .samples)
        #expect(model.state(for: .samples).loadMoreError != nil)
        await model.retry(for: .samples)
        #expect(model.state(for: .samples).loadMoreError == nil)
        #expect(model.state(for: .samples).sampleRows.map(\.uuid) == ["u1", "u2"])
        #expect(intakeCalls == 1)
    }

    @Test func cancelledDatasetAndReportPreviewLoadsClearLoadingStateForReload() async {
        let hub = FakeHub()
        var delayStrength = true
        var delayIntakeMore = true
        var delayPreview = true
        hub.onAsync("GET", "/api/v1/assistant/health/history/strength") { _ in
            if delayStrength {
                try await Task.sleep(for: .seconds(5))
            }
            return Data(#"{"changes":[{"id":"s1","exercise":"row","exercise_name":"Row","weight":60,"reps":10,"warmup":false,"at":"2026-12-24T09:00:00Z","seq":1,"created_at":"2026-12-24T09:00:00Z"}],"next":"1","has_more":false}"#.utf8)
        }
        hub.onAsync("GET", "/api/v1/assistant/health/history/intake") { req in
            if req.query["after"] == "1" {
                if delayIntakeMore {
                    try await Task.sleep(for: .seconds(5))
                }
                return Data(#"{"changes":[{"id":"w2","kind":"water","amount":300,"at":"2026-12-24T09:00:00Z","note":"","seq":2,"created_at":"2026-12-24T09:00:00Z"}],"next":"2","has_more":false}"#.utf8)
            }
            return Data(#"{"changes":[{"id":"w1","kind":"water","amount":200,"at":"2026-12-24T08:00:00Z","note":"","seq":1,"created_at":"2026-12-24T08:00:00Z"}],"next":"1","has_more":true}"#.utf8)
        }
        hub.onAsync("GET", "/api/v1/machines/m1/file") { _ in
            if delayPreview {
                try await Task.sleep(for: .seconds(5))
            }
            return Data(#"{"path":"/h/r1.md","name":"r1.md","size":10,"mime":"text/markdown","text":"All normal","truncated":false,"is_dir":false}"#.utf8)
        }

        let model = HealthReadOnlyHistoryModel(deps: .init(
            api: { hub.client },
            isDemo: { false },
            hubGroup: { "home" },
            healthMachineID: { "m1" },
            defaultManagerID: { "mgr-default" }
        ))

        // 1. Cancelled initial dataset load must clear `loading` and leave `loaded == false`.
        let cancelledStrength = Task { await model.loadDataset(.strength, append: false) }
        try? await Task.sleep(for: .milliseconds(20))
        cancelledStrength.cancel()
        await cancelledStrength.value
        #expect(model.state(for: .strength).loading == false)
        #expect(model.state(for: .strength).loaded == false)
        #expect(model.state(for: .strength).error == nil)

        delayStrength = false
        await model.loadDataset(.strength, append: false)
        #expect(model.state(for: .strength).strengthRows.map(\.id) == ["s1"])

        // 2. Cancelled pagination load must clear `loadingMore` and allow retrying pagination.
        await model.loadDataset(.intake, append: false)
        let cancelledMore = Task { await model.loadMore(for: .intake) }
        try? await Task.sleep(for: .milliseconds(20))
        cancelledMore.cancel()
        await cancelledMore.value
        #expect(model.state(for: .intake).loadingMore == false)
        #expect(model.state(for: .intake).loadMoreError == nil)

        delayIntakeMore = false
        await model.loadMore(for: .intake)
        #expect(model.state(for: .intake).intakeRows.map(\.id) == ["w1", "w2"])

        // 3. Cancelled report preview must clear `loadingReportPreviews` so re-expanding succeeds.
        let report = try! JSON.decoder.decode(
            APIClient.HealthReport.self,
            from: Data(#"{"name":"r1.pdf","title":"Checkup","record_path":"/h/r1.md","size":10,"modified_at":"2026-12-20T08:00:00Z"}"#.utf8)
        )
        let cancelledPreview = Task { await model.loadReportSummary(report) }
        try? await Task.sleep(for: .milliseconds(20))
        cancelledPreview.cancel()
        await cancelledPreview.value
        #expect(!model.loadingReportPreviews.contains(report.id))
        #expect(model.reportPreviewErrors[report.id] == nil)

        delayPreview = false
        await model.loadReportSummary(report)
        #expect(model.reportPreviews[report.id] == "All normal")
    }

    /// The share button asks for the file's name as the page is drawn: it is the dataset's. Asked through the system's property of the
    /// same name it called itself until the app ended.
    @Test(arguments: HealthHistory.Dataset.allCases) func theExportHasTheDatasetsName(dataset: HealthHistory.Dataset) {
        let file: any Transferable = HealthHistoryExportFile(dataset: dataset, api: FakeHub().client, query: .init())
        #expect(file.suggestedFilename == dataset.fallbackExportFilename)
    }
}
