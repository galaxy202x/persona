import Foundation
import Observation
import PersonaWire
import SwiftUI
import UniformTypeIdentifiers

/// Permanent host-owned read-only Health history & companion archive state (#41753, part of #38391).
///
/// Uses simple generation counters per lane (no concurrency FSM) and strictly routes every request
/// through the default Manager (`api.manager(nil)`) unless an explicit non-default manager is provided.
@MainActor @Observable final class HealthReadOnlyHistoryModel {
    struct Deps {
        var api: () -> APIClient?
        var isDemo: () -> Bool
        var hubGroup: () -> String
        var healthMachineID: () -> String
        var defaultManagerID: () -> String?

        static func live(app: AppModel = .shared) -> Deps {
            Deps(
                api: { app.api },
                isDemo: { app.isDemo },
                hubGroup: { app.hubGroup },
                healthMachineID: { app.healthMachineID },
                defaultManagerID: { app.managerRoster?.defaultID }
            )
        }
    }

    struct DatasetState: Equatable {
        var intakeRows: [HealthHistory.IntakeRow] = []
        var strengthRows: [HealthHistory.StrengthRow] = []
        var sampleRows: [HealthHistory.ArchiveSampleRow] = []
        var nextCursor: String?
        var hasMore = false
        var highWater: String?
        var loaded = false
        var loading = false
        var loadingMore = false
        var error: String?
        var loadMoreError: String?

        var isEmpty: Bool {
            intakeRows.isEmpty && strengthRows.isEmpty && sampleRows.isEmpty
        }
    }

    private(set) var dataset: HealthHistory.Dataset = .intake
    private(set) var states: [HealthHistory.Dataset: DatasetState] = [:]
    private(set) var reports: [APIClient.HealthReport] = []
    private(set) var reportsLoaded = false
    private(set) var reportsError: String?
    private(set) var reportPreviews: [String: String] = [:]
    private(set) var reportPreviewErrors: [String: String] = [:]
    private(set) var loadingReportPreviews: Set<String> = []
    private(set) var memoryEntries: [AssistantMemoryEntry] = []
    private(set) var memoryLoaded = false
    private(set) var memoryError: String?
    private(set) var exportError: String?

    @ObservationIgnored private var datasetGenerations: [HealthHistory.Dataset: Int] = [:]
    @ObservationIgnored private var companionGeneration = 0
    @ObservationIgnored private var reportPreviewGenerations: [String: Int] = [:]
    @ObservationIgnored private var scopeGeneration = 0
    @ObservationIgnored private var boundScope = ""
    /// Datasets loaded before the current scope was reset. On macOS each dataset is its own expandable section whose
    /// task does not re-run when the scope changes, so `loadInitial` reloads these (the expanded Strength/Samples
    /// groups) instead of only the selected Intake dataset (#41753).
    @ObservationIgnored private var pendingReloadDatasets: Set<HealthHistory.Dataset> = []
    @ObservationIgnored private let deps: Deps
    @ObservationIgnored let explicitManager: String?

    init(manager: String? = nil, deps: Deps = .live()) {
        self.explicitManager = manager
        self.deps = deps
    }

    var currentState: DatasetState {
        states[dataset] ?? DatasetState()
    }

    func state(for dataset: HealthHistory.Dataset) -> DatasetState {
        states[dataset] ?? DatasetState()
    }

    func currentScopeKey() -> String {
        let base = deps.api()?.config.url.absoluteString ?? ""
        let group = deps.hubGroup()
        let rawDefault = deps.defaultManagerID()?.trimmingCharacters(in: .whitespacesAndNewlines) ?? ""
        let effective = HealthHistory.effectiveManager(
            manager: explicitManager,
            defaultManager: rawDefault.isEmpty ? nil : rawDefault
        ) ?? ""
        let machine = deps.healthMachineID()
        return "\(base)|\(group)|\(effective)|\(rawDefault)|\(machine)|\(deps.isDemo())"
    }

    func bindCurrentScopeIfNeeded() {
        let next = currentScopeKey()
        guard next != boundScope else { return }
        boundScope = next
        resetAll()
    }

    func resetAll() {
        scopeGeneration += 1
        pendingReloadDatasets = Set(states.compactMap { dataset, state in
            state.loaded ? dataset : nil
        })
        for ds in HealthHistory.Dataset.allCases {
            datasetGenerations[ds, default: 0] += 1
            states[ds] = DatasetState()
        }
        companionGeneration += 1
        reportPreviewGenerations = [:]
        reports = []
        reportsLoaded = false
        reportsError = nil
        reportPreviews = [:]
        reportPreviewErrors = [:]
        loadingReportPreviews = []
        memoryEntries = []
        memoryLoaded = false
        memoryError = nil
        exportError = nil
    }

    func selectDataset(_ next: HealthHistory.Dataset) async {
        bindCurrentScopeIfNeeded()
        dataset = next
        let current = state(for: next)
        if !current.loaded && !current.loading {
            await loadDataset(next, append: false)
        }
    }

    func loadInitial(includeCompanions: Bool = true) async {
        bindCurrentScopeIfNeeded()
        // A scope reset clears every dataset; reload the ones the user had opened (expanded macOS groups) together
        // with the selected dataset, rather than leaving expanded Strength/Samples sections empty until toggled.
        // All datasets and the companions start concurrently (the previous `async let` behaviour), so the extra
        // expanded groups never queue ahead of reports/memory.
        let datasetsToLoad = pendingReloadDatasets.union([dataset])
        pendingReloadDatasets = []
        async let intakeLoad: Void = datasetsToLoad.contains(.intake) ? loadDataset(.intake, append: false) : ()
        async let strengthLoad: Void = datasetsToLoad.contains(.strength) ? loadDataset(.strength, append: false) : ()
        async let samplesLoad: Void = datasetsToLoad.contains(.samples) ? loadDataset(.samples, append: false) : ()
        async let companionsLoad: Void = includeCompanions ? loadCompanions() : ()
        await intakeLoad
        await strengthLoad
        await samplesLoad
        await companionsLoad
    }

    func refresh(includeCompanions: Bool = true) async {
        bindCurrentScopeIfNeeded()
        async let historyLoad: Void = loadDataset(dataset, append: false)
        if includeCompanions {
            await loadCompanions()
        }
        await historyLoad
    }

    func retry(for target: HealthHistory.Dataset? = nil) async {
        bindCurrentScopeIfNeeded()
        let ds = target ?? dataset
        let st = state(for: ds)
        if st.loadMoreError != nil && st.hasMore {
            await loadDataset(ds, append: true)
        } else {
            await loadDataset(ds, append: false)
        }
    }

    func loadMore(for target: HealthHistory.Dataset? = nil) async {
        bindCurrentScopeIfNeeded()
        let ds = target ?? dataset
        let st = state(for: ds)
        guard st.loaded, st.hasMore, !st.loading, !st.loadingMore else { return }
        await loadDataset(ds, append: true)
    }

    func loadDataset(_ ds: HealthHistory.Dataset, append: Bool) async {
        bindCurrentScopeIfNeeded()
        guard !deps.isDemo(), let api = deps.api() else {
            var st = state(for: ds)
            st.loaded = true
            st.loading = false
            st.loadingMore = false
            states[ds] = st
            return
        }

        let scopeGenAtStart = scopeGeneration
        let scopeAtStart = boundScope
        var st = state(for: ds)
        let afterCursor = append ? st.nextCursor : nil
        if append, (st.loadingMore || !st.hasMore) { return }

        datasetGenerations[ds, default: 0] += 1
        let gen = datasetGenerations[ds, default: 0]
        if append {
            st.loadingMore = true
            st.loadMoreError = nil
        } else {
            st.loading = true
            st.error = nil
            st.loadMoreError = nil
        }
        states[ds] = st

        defer {
            if scopeGeneration == scopeGenAtStart,
               boundScope == scopeAtStart,
               datasetGenerations[ds] == gen {
                var current = state(for: ds)
                if append {
                    current.loadingMore = false
                } else {
                    current.loading = false
                }
                states[ds] = current
            }
        }

        let query = HealthHistory.Query(
            after: afterCursor,
            limit: HealthHistory.defaultLimit,
            manager: explicitManager,
            defaultManager: deps.defaultManagerID()
        )

        do {
            switch ds {
            case .intake:
                let page = try await api.healthIntakeHistory(query: query)
                guard !Task.isCancelled, scopeGeneration == scopeGenAtStart, datasetGenerations[ds] == gen, boundScope == scopeAtStart else { return }
                var updated = state(for: ds)
                updated.intakeRows = append
                    ? HealthHistory.appendUnique(existing: updated.intakeRows, incoming: page.changes, key: \.stableKey)
                    : page.changes
                updated.nextCursor = page.next
                updated.hasMore = page.hasMore
                updated.highWater = page.highWater
                updated.loaded = true
                updated.loading = false
                updated.loadingMore = false
                updated.error = nil
                updated.loadMoreError = nil
                states[ds] = updated
            case .strength:
                let page = try await api.healthStrengthHistory(query: query)
                guard !Task.isCancelled, scopeGeneration == scopeGenAtStart, datasetGenerations[ds] == gen, boundScope == scopeAtStart else { return }
                var updated = state(for: ds)
                updated.strengthRows = append
                    ? HealthHistory.appendUnique(existing: updated.strengthRows, incoming: page.changes, key: \.stableKey)
                    : page.changes
                updated.nextCursor = page.next
                updated.hasMore = page.hasMore
                updated.highWater = page.highWater
                updated.loaded = true
                updated.loading = false
                updated.loadingMore = false
                updated.error = nil
                updated.loadMoreError = nil
                states[ds] = updated
            case .samples:
                let page = try await api.healthSamplesHistory(query: query)
                guard !Task.isCancelled, scopeGeneration == scopeGenAtStart, datasetGenerations[ds] == gen, boundScope == scopeAtStart else { return }
                var updated = state(for: ds)
                updated.sampleRows = append
                    ? HealthHistory.appendUnique(existing: updated.sampleRows, incoming: page.changes, key: \.stableKey)
                    : page.changes
                updated.nextCursor = page.next
                updated.hasMore = page.hasMore
                updated.highWater = page.highWater
                updated.loaded = true
                updated.loading = false
                updated.loadingMore = false
                updated.error = nil
                updated.loadMoreError = nil
                states[ds] = updated
            }
        } catch {
            guard !Task.isCancelled, !error.isCancellation, scopeGeneration == scopeGenAtStart, datasetGenerations[ds] == gen, boundScope == scopeAtStart else { return }
            var updated = state(for: ds)
            updated.loaded = true
            updated.loading = false
            updated.loadingMore = false
            let message = error.shown ?? error.localizedDescription
            if append {
                updated.loadMoreError = message
            } else {
                updated.error = message
            }
            states[ds] = updated
        }
    }

    /// Loads Checkup Reports and Health Memory in read-only mode strictly via the default Manager.
    func loadCompanions() async {
        bindCurrentScopeIfNeeded()
        guard !deps.isDemo(), let api = deps.api() else {
            reportsLoaded = true
            memoryLoaded = true
            return
        }
        let scopeGenAtStart = scopeGeneration
        let scopeAtStart = boundScope
        companionGeneration += 1
        let gen = companionGeneration
        let machine = deps.healthMachineID()
        let defaultAPI = api.manager(HealthHistory.effectiveManager(manager: explicitManager, defaultManager: deps.defaultManagerID()))

        async let reportsResult: Result<[APIClient.HealthReport], Error> = {
            guard !machine.isEmpty else { return .success([]) }
            do { return .success(try await defaultAPI.healthReports(machine: machine)) }
            catch { return .failure(error) }
        }()
        async let memoryResult: Result<[APIClient.MemoryFile], Error> = {
            do { return .success(try await defaultAPI.assistantMemory(space: Session.healthSpace)) }
            catch { return .failure(error) }
        }()

        let (rRes, mRes) = await (reportsResult, memoryResult)
        guard !Task.isCancelled, scopeGeneration == scopeGenAtStart, companionGeneration == gen, boundScope == scopeAtStart else { return }

        switch rRes {
        case .success(let list):
            reports = list
            reportsError = nil
        case .failure(let error):
            reportsError = error.shown ?? error.localizedDescription
        }
        reportsLoaded = true

        switch mRes {
        case .success(let files):
            memoryEntries = AssistantMemoryEntry.list(files)
            memoryError = nil
        case .failure(let error):
            memoryError = error.shown ?? error.localizedDescription
        }
        memoryLoaded = true
    }

    /// Lazily loads a checkup report's summarized Markdown record in read-only mode when expanded.
    func loadReportSummary(_ report: APIClient.HealthReport) async {
        bindCurrentScopeIfNeeded()
        guard let recordPath = report.recordPath, !recordPath.isEmpty else { return }
        guard reportPreviews[report.id] == nil, !loadingReportPreviews.contains(report.id) else { return }
        guard !deps.isDemo(), let api = deps.api() else { return }
        let machine = deps.healthMachineID()
        guard !machine.isEmpty else { return }

        let scopeGenAtStart = scopeGeneration
        let scopeAtStart = boundScope
        reportPreviewGenerations[report.id, default: 0] += 1
        let gen = reportPreviewGenerations[report.id, default: 0]
        loadingReportPreviews.insert(report.id)
        reportPreviewErrors[report.id] = nil

        defer {
            if scopeGeneration == scopeGenAtStart,
               boundScope == scopeAtStart,
               reportPreviewGenerations[report.id] == gen {
                loadingReportPreviews.remove(report.id)
            }
        }

        let defaultAPI = api.manager(HealthHistory.effectiveManager(manager: explicitManager, defaultManager: deps.defaultManagerID()))
        do {
            let content = try await defaultAPI.file(machine: machine, path: recordPath, cwd: nil)
            let decoded = await Self.decodeTextOffMain(content)
            guard !Task.isCancelled, scopeGeneration == scopeGenAtStart, reportPreviewGenerations[report.id] == gen, boundScope == scopeAtStart else { return }
            loadingReportPreviews.remove(report.id)
            if let decoded, !decoded.isEmpty {
                reportPreviews[report.id] = decoded
            } else {
                reportPreviewErrors[report.id] = String(localized: "No summary text available.")
            }
        } catch {
            guard !Task.isCancelled, !error.isCancellation, scopeGeneration == scopeGenAtStart, reportPreviewGenerations[report.id] == gen, boundScope == scopeAtStart else { return }
            loadingReportPreviews.remove(report.id)
            reportPreviewErrors[report.id] = error.shown ?? error.localizedDescription
        }
    }

    /// Builds a lazy `Transferable` file descriptor for SwiftUI `ShareLink` NDJSON export.
    func exportFile(for ds: HealthHistory.Dataset) -> HealthHistoryExportFile? {
        guard !deps.isDemo(), let api = deps.api() else { return nil }
        let query = HealthHistory.Query(
            manager: explicitManager,
            defaultManager: deps.defaultManagerID()
        )
        return HealthHistoryExportFile(dataset: ds, api: api, query: query)
    }

    @concurrent nonisolated private static func decodeTextOffMain(_ content: FileContent) async -> String? {
        content.decodedText()?.trimmingCharacters(in: .whitespacesAndNewlines)
    }

    /// Static formatters (Apple Performance P4 — never instantiated inside SwiftUI `body`).
    nonisolated static let timestampFormatter: Date.FormatStyle = .dateTime.month(.abbreviated).day().hour().minute()

    nonisolated static func formattedTimestamp(_ iso: String?) -> String {
        guard let iso, !iso.isEmpty else { return "" }
        if let date = JSON.parseDate(iso) {
            return date.formatted(timestampFormatter)
        }
        return iso
    }

    nonisolated static func formattedNumber(_ value: Double, maxFractionDigits: Int = 1) -> String {
        value.formatted(.number.precision(.fractionLength(0...maxFractionDigits)))
    }
}

/// Lazy `Transferable` NDJSON export payload for SwiftUI `ShareLink`.
/// Streams the sanitized NDJSON export directly to a bounded temporary file off the main actor
/// only when the user taps Export, without buffering the full response in memory.
nonisolated struct HealthHistoryExportFile: Transferable, Sendable {
    var dataset: HealthHistory.Dataset
    var api: APIClient
    var query: HealthHistory.Query

    var suggestedFilename: String { dataset.fallbackExportFilename }

    static var transferRepresentation: some TransferRepresentation {
        FileRepresentation(exportedContentType: .plainText) { item in
            let exported = try await item.api.exportHealthHistory(
                item.dataset,
                query: item.query,
                toDirectory: HealthHistory.defaultExportDirectory()
            )
            return SentTransferredFile(exported.fileURL, allowAccessingOriginalFile: true)
        }
        .suggestedFileName { $0.dataset.fallbackExportFilename } // `suggestedFilename` here is Transferable's own, which asks this again
    }
}
