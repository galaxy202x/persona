#if os(iOS)
import CryptoKit
import Foundation
import PersonaWire
import SwiftUI
import TasksKernel
import TaskWorkspace

// MARK: - Formatting & Tone Helpers (Pure, P4-compliant)

/// Pure formatting and semantic tone helpers for the read-only Direction OKR board (#41219).
/// Never recomputes business completion rates: renders authoritative server values verbatim.
nonisolated enum DirectionOKRFormat {
    private static let shortDateStyle = Date.FormatStyle(date: .abbreviated, time: .omitted)

    /// Formats the series' current value, returning `"—"` whenever measurement data is absent
    /// (server omitted `current`, `measurement_trust == "missing"`, `target_status == "no_measurement"`,
    /// or a definition-migration / untrusted fallback with no backing observation).
    ///
    /// A value still short of `target` that rounds to the same text as it gets one more decimal, so 99.86% is not shown
    /// as the 99.9% it has not reached.
    static func currentValue(for series: DirectionOKRSeriesState?, unit: String?, target: Double? = nil) -> String {
        guard let series, series.hasCurrentMeasurement, let current = series.current else { return "—" }
        let text = value(current, unit: unit)
        guard series.targetStatus == .notAchieved, let target, text == value(target, unit: unit) else { return text }
        return value(current, unit: unit, extraDigits: 1)
    }

    static func signedDelta(for series: DirectionOKRSeriesState?, unit: String?) -> String {
        guard let series, series.hasCurrentMeasurement, let netChange = series.netChange else { return "—" }
        return signedDelta(netChange, unit: unit)
    }

    static func percent(for series: DirectionOKRSeriesState?) -> String? {
        guard let series, series.hasCurrentMeasurement else { return nil }
        return percent(series.progressRatio)
    }

    static func changeRate(for series: DirectionOKRSeriesState?) -> String? {
        guard let series, series.hasCurrentMeasurement else { return nil }
        return changeRate(series.changeRate)
    }

    static func clampedProgress(for series: DirectionOKRSeriesState?) -> Double? {
        guard let series, series.hasCurrentMeasurement else { return nil }
        return clampedProgress(series.progressRatio)
    }

    static func value(_ number: Double, unit: String?, extraDigits: Int = 0) -> String {
        guard number.isFinite else { return "—" }
        let formatted = formatNumber(number, extraDigits: extraDigits)
        guard let unit = unit?.trimmingCharacters(in: .whitespacesAndNewlines), !unit.isEmpty else {
            return formatted
        }
        if unit == "%" { return "\(formatted)%" }
        return "\(formatted) \(unit)"
    }

    static func signedDelta(_ delta: Double, unit: String?) -> String {
        guard delta.isFinite else { return "—" }
        let cleanUnit = unit?.trimmingCharacters(in: .whitespacesAndNewlines) ?? ""
        if abs(delta) < 1e-9 {
            if cleanUnit == "%" { return "0%" }
            return cleanUnit.isEmpty ? "0" : "0 \(cleanUnit)"
        }
        let sign = delta > 0 ? "+" : "−"
        let formatted = formatNumber(abs(delta))
        if cleanUnit == "%" { return "\(sign)\(formatted)%" }
        return cleanUnit.isEmpty ? "\(sign)\(formatted)" : "\(sign)\(formatted) \(cleanUnit)"
    }

    static func percent(_ ratio: Double?) -> String? {
        guard let ratio, ratio.isFinite else { return nil }
        let pct = (ratio * 100).rounded()
        guard pct.isFinite else { return nil }
        let normalized = pct == 0 ? 0.0 : pct
        return "\(normalized.formatted(.number.precision(.fractionLength(0)).grouping(.never)))%"
    }

    static func changeRate(_ rate: Double?) -> String? {
        guard let rate, rate.isFinite else { return nil }
        let pct = rate * 100
        guard pct.isFinite else { return nil }
        if abs(pct) < 0.05 { return "0%" }
        let sign = pct > 0 ? "+" : "−"
        let absPct = abs(pct)
        let text = absPct.formatted(.number.precision(.fractionLength(1)))
        return "\(sign)\(text)%"
    }

    /// Clamps the authoritative `progressRatio` visually to `0...1` for a progress bar without altering the number.
    static func clampedProgress(_ ratio: Double?) -> Double? {
        guard let ratio, ratio.isFinite else { return nil }
        return min(max(ratio, 0), 1)
    }

    static func periodRange(start: Date?, end: Date?) -> String? {
        guard let start, let end else { return nil }
        return "\(start.formatted(shortDateStyle)) – \(end.formatted(shortDateStyle))"
    }

    static func cycleStatusLabel(phase: DirectionOKRCyclePhase, status: DirectionOKRCycleStatus) -> String {
        switch status {
        case .paused: return String(localized: "Paused [Direction OKR]")
        case .completed: return String(localized: "Completed [Direction OKR]")
        case .archived: return String(localized: "Archived [Direction OKR]")
        case .draft: return String(localized: "Draft [Direction OKR]")
        case .active, .unknown:
            switch phase {
            case .planning: return String(localized: "Planning [Direction OKR]")
            case .tracking: return String(localized: "Tracking [Direction OKR]")
            case .review: return String(localized: "In Review [Direction OKR]")
            case .closed: return String(localized: "Closed [Direction OKR]")
            case .unknown: return String(localized: "Tracking [Direction OKR]")
            }
        }
    }

    static func targetStatusLabel(_ status: DirectionOKRTargetStatus) -> String? {
        switch status {
        case .achieved: String(localized: "Achieved [Direction OKR]")
        case .notAchieved: String(localized: "In Progress [Direction OKR]")
        case .incomparable: String(localized: "Incomparable [Direction OKR]")
        case .noBaseline: String(localized: "No Baseline [Direction OKR]")
        case .noMeasurement: String(localized: "No Data [Direction OKR]")
        case .notConfigured, .unknown: nil
        }
    }

    static func budgetStatusLabel(_ status: DirectionOKRBudgetStatus) -> String? {
        switch status {
        case .within: String(localized: "Within Budget [Direction OKR]")
        case .exceeded: String(localized: "Over Budget [Direction OKR]")
        case .unknown: String(localized: "Budget Unknown [Direction OKR]")
        case .notConfigured, .other: nil
        }
    }

    static func freshnessLabel(
        freshness: DirectionOKRFreshnessState?,
        trust: DirectionOKRMeasurementTrust? = nil
    ) -> String? {
        if let trust {
            switch trust {
            case .definitionChanged: return String(localized: "Definition Changed [Direction OKR]")
            case .untrusted: return String(localized: "Untrusted Data [Direction OKR]")
            case .provisional: return String(localized: "Provisional [Direction OKR]")
            case .missing: return String(localized: "No Data [Direction OKR]")
            case .trusted, .unknown: break
            }
        }
        switch freshness {
        case .fresh: return String(localized: "Fresh [Direction OKR]")
        case .stale: return String(localized: "Stale [Direction OKR]")
        case .missing: return String(localized: "No Data [Direction OKR]")
        case .unknown, nil: return nil
        }
    }

    static func presentationKindLabel(_ kind: DirectionOKRPresentationKind?) -> String {
        switch kind {
        case .matrixGrid: String(localized: "Matrix [Direction OKR]")
        case .chart: String(localized: "Chart [Direction OKR]")
        case .table, .unknown, nil: String(localized: "Table [Direction OKR]")
        }
    }

    static func scopeSummary(_ range: DirectionOKRPresentationPageRange) -> String? {
        guard range.totalRows > 0 else { return nil }
        if range.isCompleteScope {
            return String(localized: "All \(range.totalRows) rows [Direction OKR]")
        }
        return String(localized: "Rows \(range.startRow)–\(range.endRow) of \(range.totalRows) [Direction OKR]")
    }

    private static func formatNumber(_ value: Double, extraDigits: Int = 0) -> String {
        let absVal = abs(value)
        let isWhole = value.rounded(.towardZero) == value
        let maxFrac = ((absVal >= 100 || isWhole) ? 0 : (absVal >= 10 ? 1 : 2)) + extraDigits
        let normalized = absVal < 0.5 * pow(10, -Double(maxFrac)) ? 0.0 : value // never "-0"
        return normalized.formatted(.number.precision(.fractionLength(0...maxFrac)))
    }
}

/// MainActor-isolated chip look helpers that construct `Chip.Look` and read `Theme` colors.
@MainActor
extension DirectionOKRFormat {
    static func targetStatusLook(_ status: DirectionOKRTargetStatus) -> Chip.Look {
        switch status {
        case .achieved: .tint(Theme.positive)
        case .incomparable: .tint(Theme.softTint(Theme.caution), text: Theme.cautionText)
        case .notAchieved, .noBaseline, .noMeasurement, .notConfigured, .unknown: .neutral
        }
    }

    static func budgetStatusLook(_ status: DirectionOKRBudgetStatus) -> Chip.Look {
        switch status {
        case .within: .tint(Theme.positive)
        case .exceeded: .tint(Theme.danger)
        case .unknown, .notConfigured, .other: .neutral
        }
    }

    static func freshnessLook(
        freshness: DirectionOKRFreshnessState?,
        trust: DirectionOKRMeasurementTrust? = nil
    ) -> Chip.Look {
        if let trust {
            switch trust {
            case .definitionChanged, .provisional:
                return .tint(Theme.softTint(Theme.caution), text: Theme.cautionText)
            case .untrusted, .missing:
                return .tint(Theme.danger)
            case .trusted, .unknown:
                break
            }
        }
        switch freshness {
        case .fresh: return .tint(Theme.positive)
        case .stale: return .tint(Theme.softTint(Theme.caution), text: Theme.cautionText)
        case .missing: return .tint(Theme.danger)
        case .unknown, nil: return .neutral
        }
    }
}

// MARK: - Host Entry 1: DirectionPage Section

/// Read-only Direction OKR section mounted inside `DirectionPage`'s `List` (#41219).
/// Silently degrades when the module is disabled or the Hub returns 404/501/503, never blocking
/// `In Progress` or `Added Here`. Strictly resets state on direction, account, manager, or tenure switch.
struct DirectionOKRPageSection: View {
    let store: DirectionOKRStore

    var body: some View {
        Group {
            if !store.isUnavailable {
                if let board = store.board.value, board.hasDisplayableContent {
                    Section {
                        DirectionOKRBoardBody(store: store, board: board)
                            // A container of its own: on the Section the identifier replaced every child's.
                            .accessibilityElement(children: .contain)
                            .accessibilityIdentifier("direction-okr-section")
                            .themedRow()
                    } header: {
                        DirectionOKRSectionHeader(
                            title: board.cycle?.cycle.title,
                            loading: store.board.isLoading || store.presentationLoading,
                            onRefresh: { Task { await store.refresh() } }
                        )
                    }
                } else if case .failed(let error, previous: nil) = store.board {
                    Section {
                        NoticeBanner(
                            text: TasksKernelFormat.errorMessage(error),
                            tone: .caution,
                            symbol: Theme.Icon.error
                        ) {
                            Button { retry() } label: {
                                Text("Retry [Tasks Kernel]").lineLimit(1).minimumScaleFactor(0.8)
                            }
                            .accessibilityIdentifier("direction-okr-retry")
                        }
                        .themedRow()
                    } header: {
                        Text("OKR [Direction OKR]")
                    }
                }
            }
        }
    }

    private func retry() {
        Task { await store.refresh() }
    }
}

/// Finds the direction's scope and loads its board for `DirectionOKRPageSection`. It goes on the page's `List`, which is
/// always there: the section has no view until a board is loaded, and SwiftUI runs no modifier of an empty view.
struct DirectionOKRPageHost: ViewModifier {
    let directionID: String
    let store: DirectionOKRStore
    @State private var hostScope: DirectionOKRHostSnapshot? = nil

    func body(content: Content) -> some View {
        content
            .background {
                DirectionOKRHostScopeWatcher(directionID: directionID) { next in
                    if hostScope != next {
                        hostScope = next
                        if next?.scope != store.scope {
                            store.setScope(next?.scope, client: nil)
                        }
                    }
                }
            }
            .task(id: hostScope?.scope) {
                await bindAndLoad(hostScope)
            }
    }

    private func bindAndLoad(_ snapshot: DirectionOKRHostSnapshot?) async {
        guard let snapshot, let api = AppModel.shared.api else {
            store.setScope(nil, client: nil)
            return
        }
        let transport = TasksKernelTransportAdapter.make(api: api)
        let client = TaskWorkspaceClient(transport: transport, manager: snapshot.scope.manager)
        store.setScope(snapshot.scope, client: client)
        await store.loadBoard()
    }
}

// MARK: - Host Entry 2: TaskWorkspaceBoardView Direction Card

/// Read-only Direction OKR card mounted above board columns when `TaskWorkspaceBoardView`
/// is filtered to a specific direction (#41219).
struct DirectionOKRWorkspaceCard: View {
    let store: DirectionOKRStore

    var body: some View {
        Group {
            if !store.isUnavailable, let board = store.board.value, board.hasDisplayableContent {
                VStack(alignment: .leading, spacing: Theme.Space.s) {
                    DirectionOKRSectionHeader(
                        title: board.cycle?.cycle.title,
                        loading: store.board.isLoading || store.presentationLoading,
                        onRefresh: { Task { await store.refresh() } }
                    )
                    DirectionOKRBoardBody(store: store, board: board)
                }
                .padding(Theme.Space.m)
                .background(Theme.Fill.well, in: .rect(cornerRadius: Theme.Radius.card, style: .continuous))
                .accessibilityElement(children: .contain)
                .accessibilityIdentifier("tasksKernel.workspace.board.okr")
            }
        }
    }
}

/// Loads the board for `DirectionOKRWorkspaceCard`. It goes on the task board's `ScrollView`, for the reason
/// `DirectionOKRPageHost` gives. With no direction picked the store is cleared.
struct DirectionOKRWorkspaceHost: ViewModifier {
    let directionID: ConversationID?
    let manager: TaskManagerID
    let session: TasksKernelSession
    let store: DirectionOKRStore

    private var desiredScope: DirectionOKRScope? {
        guard let directionID, !directionID.rawValue.isEmpty,
              let accountID = session.accountScopeFingerprint else {
            return nil
        }
        return DirectionOKRScope(
            accountID: accountID,
            manager: manager,
            directionID: directionID
        )
    }

    func body(content: Content) -> some View {
        content
            .onChange(of: desiredScope) { _, next in
                if next != store.scope {
                    store.setScope(next, client: nil)
                }
            }
            .task(id: desiredScope) {
                guard let scope = desiredScope,
                      let client = session.makeTaskWorkspaceClient(for: manager) else {
                    store.setScope(nil, client: nil)
                    return
                }
                store.setScope(scope, client: client)
                await store.loadBoard()
            }
    }
}

// MARK: - Narrow AppModel Scope Watcher (P5)

private nonisolated struct DirectionOKRHostSnapshot: Equatable, Sendable {
    let scope: DirectionOKRScope
}

/// Zero-layout watcher that extracts account, Hub, and Manager identity without making
/// `DirectionPage` observe unrelated `AppModel` properties (P5).
private struct DirectionOKRHostScopeWatcher: View {
    @Environment(AppModel.self) private var app
    let directionID: String
    let onChange: (DirectionOKRHostSnapshot?) -> Void

    private var snapshot: DirectionOKRHostSnapshot? {
        guard let hub = app.hub, !directionID.isEmpty else { return nil }
        let managerRaw: String
        if let roster = app.managerRoster, roster.isMulti {
            managerRaw = roster.owner(app.assistantManagerID)
        } else if let current = app.currentAssistant?.id, !current.isEmpty {
            managerRaw = current
        } else if let def = app.managerRoster?.defaultID, !def.isEmpty {
            managerRaw = def
        } else {
            return nil
        }
        let digest = SHA256.hash(data: Data(hub.config.token.utf8))
        let fingerprint = digest.prefix(8).map { String(format: "%02x", $0) }.joined()
        let accountID = "\(hub.group)|\(hub.config.url.absoluteString)|\(fingerprint)"
        let scope = DirectionOKRScope(
            accountID: accountID,
            manager: TaskManagerID(managerRaw),
            directionID: ConversationID(directionID)
        )
        return DirectionOKRHostSnapshot(scope: scope)
    }

    var body: some View {
        Color.clear
            .onChange(of: snapshot, initial: true) { _, next in
                onChange(next)
            }
    }
}

// MARK: - Shared Read-Only Board Body

private struct DirectionOKRSectionHeader: View {
    let title: String?
    let loading: Bool
    let onRefresh: () -> Void

    var body: some View {
        HStack(spacing: Theme.Space.s) {
            ThemedIcon(Theme.Icon.goal)
                .font(Theme.Font.captionStrong)
                .foregroundStyle(Theme.accent)
                .accessibilityHidden(true)

            Text(title?.isEmpty == false ? title! : String(localized: "OKR [Direction OKR]"))
                .font(Theme.Font.sectionHeader)
                // A color of its own: a List header is dimmed already, so `.secondary` came out at 1.7:1 there.
                .foregroundStyle(Theme.Reply.secondaryInk)
                .lineLimit(1)

            Spacer(minLength: Theme.Space.xs)

            if loading {
                ProgressView()
                    .controlSize(.mini)
                    .accessibilityLabel(String(localized: "Refreshing… [Direction OKR]"))
            } else {
                Button { retry() } label: {
                    ThemedIcon(Theme.Icon.retry)
                        .font(Theme.Font.captionStrong)
                        .foregroundStyle(Theme.accent)
                        .scaledFrame(width: Theme.Size.wellXS, height: Theme.Size.wellXS)
                        .contentShape(.rect)
                }
                .buttonStyle(.borderless)
                .tapTargetOutset(.all)
                .accessibilityLabel(String(localized: "Refresh OKR [Direction OKR]"))
                .accessibilityIdentifier("direction-okr-refresh")
            }
        }
    }

    private func retry() {
        Haptics.tap()
        onRefresh()
    }
}

/// Authoritative scalar header (cycle summary, metrics, freshness) + default-collapsed custom details.
struct DirectionOKRBoardBody: View {
    let store: DirectionOKRStore
    let board: DirectionOKRBoard

    var body: some View {
        VStack(alignment: .leading, spacing: Theme.Space.m) {
            if let cycle = board.cycle?.cycle {
                DirectionOKRCycleHeader(cycle: cycle)
            }

            if case .failed(let error, previous: .some) = store.board {
                NoticeBanner(
                    text: TasksKernelFormat.errorMessage(error),
                    tone: .caution,
                    symbol: Theme.Icon.error
                ) {
                    Button { retry() } label: {
                        Text("Retry [Tasks Kernel]").lineLimit(1).minimumScaleFactor(0.8)
                    }
                    .accessibilityIdentifier("direction-okr-inline-retry")
                }
            }

            if !board.metrics.isEmpty {
                VStack(alignment: .leading, spacing: Theme.Space.s) {
                    ForEach(board.metrics) { metricBoard in
                        DirectionOKRMetricRow(metricBoard: metricBoard)
                    }
                }
            }

            DirectionOKRPresentationDisclosure(store: store)
        }
        .padding(.vertical, Theme.Space.xs)
    }

    private func retry() {
        Haptics.tap()
        Task { await store.refresh() }
    }
}

private struct DirectionOKRCycleHeader: View, Equatable {
    let cycle: DirectionOKRCycle

    var body: some View {
        VStack(alignment: .leading, spacing: Theme.Space.xs) {
            if let objective = cycle.objective?.trimmingCharacters(in: .whitespacesAndNewlines),
               !objective.isEmpty {
                Text(objective)
                    .font(Theme.Font.secondary)
                    .foregroundStyle(.primary)
                    .fixedSize(horizontal: false, vertical: true)
            }

            FlowLayoutRow(spacing: Theme.Space.sm) {
                Chip(
                    text: DirectionOKRFormat.cycleStatusLabel(phase: cycle.phase, status: cycle.status),
                    look: cycle.status == .completed ? .tint(Theme.positive) : .neutral,
                    compact: true
                )

                if let period = DirectionOKRFormat.periodRange(start: cycle.periodStart, end: cycle.periodEnd) {
                    Chip(
                        text: period,
                        symbol: Theme.Icon.calendarView,
                        look: .neutral,
                        shrinks: true,
                        compact: true
                    )
                }
            }
        }
        .accessibilityElement(children: .combine)
        .accessibilityIdentifier("direction-okr-cycle-header")
    }
}

private struct DirectionOKRMetricRow: View, Equatable {
    let metricBoard: DirectionOKRMetricBoard

    var body: some View {
        let spec = metricBoard.metric
        let primary = metricBoard.primarySeries
        let hasMeasurement = primary?.hasCurrentMeasurement == true
        let targetLabel = primary.flatMap { DirectionOKRFormat.targetStatusLabel($0.targetStatus) }
        let freshnessLabel = primary.flatMap { series -> String? in
            if let label = DirectionOKRFormat.freshnessLabel(freshness: series.freshnessState, trust: series.measurementTrust) {
                return label
            }
            return series.hasCurrentMeasurement ? nil : String(localized: "No Data [Direction OKR]")
        }

        VStack(alignment: .leading, spacing: Theme.Space.xs) {
            BesideOrUnder(alignment: .firstTextBaseline) {
                Text(spec.title)
                    .font(Theme.Font.secondaryStrong)
                    .foregroundStyle(.primary)
                    .lineLimit(2)
                    .multilineTextAlignment(.leading)

                Text(DirectionOKRFormat.currentValue(for: primary, unit: spec.unit, target: spec.target))
                    .font(Theme.Font.heading.monospacedDigit())
                    .foregroundStyle(hasMeasurement ? .primary : .secondary)
                    .lineLimit(1)
            }

            if let primary, let clamped = DirectionOKRFormat.clampedProgress(for: primary) {
                HStack(spacing: Theme.Space.s) {
                    ProgressView(value: clamped)
                        .tint(primary.targetStatus == .achieved ? Theme.positive : Theme.accent)
                        .accessibilityHidden(true) // stops at 100%; the number beside it is what is read
                    if let pctText = DirectionOKRFormat.percent(for: primary) {
                        Text(pctText)
                            .font(Theme.Font.captionStrong.monospacedDigit())
                            .foregroundStyle(.secondary)
                            .lineLimit(1)
                    }
                }
            }

            if let primary {
                FlowLayoutRow(spacing: Theme.Space.sm) {
                    if let targetLabel {
                        Chip(
                            text: targetLabel,
                            look: DirectionOKRFormat.targetStatusLook(primary.targetStatus),
                            compact: true
                        )
                    }

                    if let budgetLabel = DirectionOKRFormat.budgetStatusLabel(primary.budgetStatus) {
                        Chip(
                            text: budgetLabel,
                            look: DirectionOKRFormat.budgetStatusLook(primary.budgetStatus),
                            compact: true
                        )
                    }

                    if let freshness = freshnessLabel, freshness != targetLabel {
                        Chip(
                            text: freshness,
                            look: DirectionOKRFormat.freshnessLook(
                                freshness: primary.freshnessState,
                                trust: primary.measurementTrust
                            ),
                            compact: true
                        )
                    }

                    if let baseline = spec.baseline {
                        Chip(
                            text: String(localized: "Baseline \(DirectionOKRFormat.value(baseline, unit: spec.unit)) [Direction OKR]"),
                            look: .neutral,
                            shrinks: true,
                            compact: true
                        )
                    }

                    if let target = spec.target {
                        Chip(
                            text: String(localized: "Target \(DirectionOKRFormat.value(target, unit: spec.unit)) [Direction OKR]"),
                            look: .neutral,
                            shrinks: true,
                            compact: true
                        )
                    }

                    if let rateText = DirectionOKRFormat.changeRate(for: primary) {
                        Chip(
                            text: rateText,
                            look: .neutral,
                            compact: true
                        )
                    }

                    if let measuredAt = primary.lastMeasuredAt {
                        Text(WhenText.text(of: measuredAt))
                            .font(Theme.Font.label)
                            .foregroundStyle(.secondary)
                            .lineLimit(1)
                    }
                }
            }
        }
        .padding(Theme.Space.s)
        .frame(maxWidth: .infinity, alignment: .leading)
        .background(Theme.Fill.chip, in: .rect(cornerRadius: Theme.Radius.control, style: .continuous))
        .accessibilityElement(children: .combine)
        .accessibilityIdentifier("direction-okr-metric.\(spec.id)")
    }
}

// MARK: - Opt-In Custom Presentation Disclosure

private struct DirectionOKRPresentationDisclosure: View {
    let store: DirectionOKRStore

    var body: some View {
        VStack(alignment: .leading, spacing: Theme.Space.s) {
            Button { toggleExpanded() } label: {
                HStack(spacing: Theme.Space.xs) {
                    DisclosureChevron(open: store.presentationExpanded)
                        .font(Theme.Font.captionStrong)
                        .foregroundStyle(Theme.accent)
                    Text("Custom Details [Direction OKR]")
                        .font(Theme.Font.captionStrong)
                        .foregroundStyle(Theme.accent)
                        .lineLimit(1)
                        .minimumScaleFactor(0.8)
                    Spacer(minLength: Theme.Space.xs)
                    if store.presentationLoading {
                        ProgressView().controlSize(.mini)
                    }
                }
                .padding(.vertical, Theme.Space.xs)
                .tapTargetOutset()
            }
            .buttonStyle(.borderless)
            .accessibilityValue(
                store.presentationExpanded
                    ? String(localized: "Expanded")
                    : String(localized: "Collapsed [Readiness Card ee6046]")
            )
            .accessibilityIdentifier("direction-okr-presentation-toggle")

            if store.presentationExpanded {
                DirectionOKRPresentationBody(store: store)
                    .transition(.opacity)
            }
        }
    }

    private func toggleExpanded() {
        Haptics.tap()
        Task { await store.togglePresentation() }
    }
}

private struct DirectionOKRPresentationBody: View {
    let store: DirectionOKRStore

    var body: some View {
        VStack(alignment: .leading, spacing: Theme.Space.s) {
            if store.presentationLoading && store.presentation == nil {
                HStack(spacing: Theme.Space.s) {
                    RowProgress()
                    Text("Loading details… [Direction OKR]")
                        .font(Theme.Font.caption)
                        .foregroundStyle(.secondary)
                }
                .accessibilityIdentifier("direction-okr-presentation-loading")
            } else if let error = store.presentationError {
                NoticeBanner(
                    text: TasksKernelFormat.errorMessage(error),
                    tone: .caution,
                    symbol: Theme.Icon.error
                ) {
                    Button { retry() } label: {
                        Text("Retry [Tasks Kernel]").lineLimit(1).minimumScaleFactor(0.8)
                    }
                    .accessibilityIdentifier("direction-okr-presentation-retry")
                }
                .accessibilityIdentifier("direction-okr-presentation-error")
            } else if let presentation = store.presentation {
                presentationStatusView(presentation)
            } else if store.presentationLoaded {
                NoticeBanner(
                    text: String(localized: "No custom detail view is configured for this direction. [Direction OKR]"),
                    tone: .neutral,
                    symbol: Theme.Icon.info
                )
                .accessibilityIdentifier("direction-okr-presentation-unconfigured")
            }
        }
    }

    @ViewBuilder
    private func presentationStatusView(_ presentation: DirectionOKRPresentationView) -> some View {
        switch presentation.status {
        case .unconfigured:
            NoticeBanner(
                text: String(localized: "No custom detail view is configured for this direction. [Direction OKR]"),
                tone: .neutral,
                symbol: Theme.Icon.info
            )
            .accessibilityIdentifier("direction-okr-presentation-unconfigured")

        case .noFacts:
            NoticeBanner(
                text: String(localized: "No structured detail rows recorded yet. [Direction OKR]"),
                tone: .neutral,
                symbol: Theme.Icon.info
            ) {
                Button { retry() } label: {
                    Text("Refresh [Direction OKR]").lineLimit(1).minimumScaleFactor(0.8)
                }
            }
            .accessibilityIdentifier("direction-okr-presentation-no-facts")

        case .viewTooLarge:
            NoticeBanner(
                text: String(localized: "Detail view exceeds display size limit. Authoritative summary above remains current. [Direction OKR]"),
                tone: .caution,
                symbol: Theme.Icon.info
            )
            .accessibilityIdentifier("direction-okr-presentation-too-large")

        case .contractChanged:
            NoticeBanner(
                text: String(localized: "Detail view layout is out of date after a metric contract change. [Direction OKR]"),
                tone: .caution,
                symbol: Theme.Icon.error
            )
            .accessibilityIdentifier("direction-okr-presentation-contract-changed")

        case .coherenceConflict:
            NoticeBanner(
                text: String(localized: "Snapshot updated while viewing details. Load the latest snapshot to continue. [Direction OKR]"),
                tone: .caution,
                symbol: Theme.Icon.error
            ) {
                Button { retry() } label: {
                    Text("Load Latest [Direction OKR]").lineLimit(1).minimumScaleFactor(0.8)
                }
                .accessibilityIdentifier("direction-okr-presentation-reload-latest")
            }
            .accessibilityIdentifier("direction-okr-presentation-coherence-conflict")

        case .unknown:
            NoticeBanner(
                text: String(localized: "Custom detail view is unavailable on this version. Authoritative summary above remains current. [Direction OKR]"),
                tone: .neutral,
                symbol: Theme.Icon.info
            )
            .accessibilityIdentifier("direction-okr-presentation-unknown")

        case .active:
            activePresentationView(presentation)
        }
    }

    @ViewBuilder
    private func activePresentationView(_ presentation: DirectionOKRPresentationView) -> some View {
        let range = store.pageRange ?? DirectionOKRPresentationPageRange.compute(from: presentation)

        VStack(alignment: .leading, spacing: Theme.Space.s) {
            // Calm metadata strip: kind, scope completeness, freshness, measured time, layout revision, refresh.
            HStack(alignment: .top, spacing: Theme.Space.s) {
                FlowLayoutRow(spacing: Theme.Space.sm) {
                    Chip(
                        text: DirectionOKRFormat.presentationKindLabel(presentation.kind),
                        look: .neutral,
                        compact: true
                    )

                    if let scopeText = DirectionOKRFormat.scopeSummary(range) {
                        Chip(
                            text: scopeText,
                            look: range.isCompleteScope ? .tint(Theme.positive) : .tint(Theme.accent),
                            shrinks: true,
                            compact: true
                        )
                    }

                    if let freshness = DirectionOKRFormat.freshnessLabel(freshness: presentation.freshnessState) {
                        Chip(
                            text: freshness,
                            look: DirectionOKRFormat.freshnessLook(freshness: presentation.freshnessState),
                            compact: true
                        )
                    }

                    if let measuredAt = presentation.measuredAt {
                        Text(WhenText.text(of: measuredAt))
                            .font(Theme.Font.label)
                            .foregroundStyle(.secondary)
                            .lineLimit(1)
                    }

                    if let rev = presentation.layoutRevision, rev > 0, let safeRev = Int(exactly: rev) {
                        Text(String(localized: "Layout v\(safeRev) [Direction OKR]"))
                            .font(Theme.Font.label.monospacedDigit())
                            .foregroundStyle(.secondary)
                            .lineLimit(1)
                    }
                }
                .frame(maxWidth: .infinity, alignment: .leading)

                Button { retry() } label: {
                    ThemedIcon(Theme.Icon.retry)
                        .font(Theme.Font.captionStrong)
                        .foregroundStyle(Theme.accent)
                        .scaledFrame(width: Theme.Size.wellXS, height: Theme.Size.wellXS)
                        .contentShape(.rect)
                }
                .buttonStyle(.borderless)
                .disabled(store.presentationLoading)
                .tapTargetOutset(.all)
                .accessibilityLabel(String(localized: "Refresh Details [Direction OKR]"))
                .accessibilityIdentifier("direction-okr-presentation-refresh")
            }

            // Snapshot / layout drift banner with one-click reload of latest snapshot.
            if let drift = store.drift {
                NoticeBanner(
                    text: drift == .layoutChanged
                        ? String(localized: "Detail layout changed while paging. Load the latest snapshot to view it. [Direction OKR]")
                        : String(localized: "A newer snapshot is available. Paging paused to avoid mixing data. [Direction OKR]"),
                    tone: .caution,
                    symbol: Theme.Icon.error
                ) {
                    Button { retry() } label: {
                        Text("Load Latest [Direction OKR]").lineLimit(1).minimumScaleFactor(0.8)
                    }
                    .disabled(store.presentationLoading)
                    .accessibilityIdentifier("direction-okr-presentation-reload-latest")
                }
                .accessibilityIdentifier("direction-okr-presentation-drift")
            }

            // Whole-view atomic render or fallback degradation.
            switch store.renderDecision ?? DirectionOKRPresentationValidator.evaluate(presentation) {
            case .render(let safeView):
                ExtensionEvidenceView(view: safeView)
                    .padding(Theme.Space.s)
                    .frame(maxWidth: .infinity, alignment: .leading)
                    .background(Theme.Fill.well, in: .rect(cornerRadius: Theme.Radius.control, style: .continuous))
                    .accessibilityIdentifier("direction-okr-presentation-evidence")

            case .fallbackText(let fallback, _):
                VStack(alignment: .leading, spacing: Theme.Space.xs) {
                    NoticeBanner(
                        text: String(localized: "Custom view isn't fully supported on this device. Showing text summary instead. [Direction OKR]"),
                        tone: .neutral,
                        symbol: Theme.Icon.info
                    )
                    Text(verbatim: fallback)
                        .font(Theme.Font.secondary)
                        .foregroundStyle(.secondary)
                        .textSelection(.enabled)
                        .fixedSize(horizontal: false, vertical: true)
                        .padding(Theme.Space.s)
                        .frame(maxWidth: .infinity, alignment: .leading)
                        .background(Theme.Fill.well, in: .rect(cornerRadius: Theme.Radius.control, style: .continuous))
                }
                .accessibilityIdentifier("direction-okr-presentation-degraded-text")

            case .nativeHeaderOnly:
                NoticeBanner(
                    text: String(localized: "Custom view couldn't be rendered. Authoritative summary above remains current. [Direction OKR]"),
                    tone: .neutral,
                    symbol: Theme.Icon.info
                )
                .accessibilityIdentifier("direction-okr-presentation-degraded-native")
            }

            // Same-snapshot pagination footer pinned to observation_id.
            if range.totalPages > 1 || range.hasPrev || range.hasNext {
                Stepper(
                    onIncrement: range.hasNext && !store.presentationLoading ? {
                        Haptics.tap()
                        Task { await store.goToPage(range.page + 1) }
                    } : nil,
                    onDecrement: range.hasPrev && !store.presentationLoading ? {
                        Haptics.tap()
                        Task { await store.goToPage(range.page - 1) }
                    } : nil
                ) {
                    Text(String(localized: "Page \(range.page) of \(range.totalPages) [Direction OKR]"))
                        .font(Theme.Font.caption.monospacedDigit())
                        .foregroundStyle(.secondary)
                        .lineLimit(1)
                }
                .accessibilityIdentifier("direction-okr-presentation-pager")
            }
        }
    }

    private func retry() {
        Haptics.tap()
        Task { await store.reloadLatestPresentation() }
    }
}
#endif
