#if os(iOS)
import PersonaModuleAPI
import PersonaWire
import SwiftUI

/// Localized display names for configurable timeline classes and scene options.
enum TimelineLayoutText {
    static func classTitle(_ id: UIPlacementTimelineClassID) -> String {
        switch id {
        case .supervision: String(localized: "Supervision [Timeline Layout]")
        case .conversationRelay: String(localized: "Conversation Relay [Timeline Layout]")
        case .patrolFollowup: String(localized: "Patrol Follow-ups [Timeline Layout]")
        case .scheduledTask: String(localized: "Scheduled Tasks [Timeline Layout]")
        case .settledDispatch: String(localized: "Settled Dispatches [Timeline Layout]")
        case .settledApproval: String(localized: "Settled Approvals [Timeline Layout]")
        case .inboxAutoForward: String(localized: "Inbox Auto-Forwards [Timeline Layout]")
        case .extensionInfo: String(localized: "Extension Updates [Timeline Layout]")
        case .taskDoneNotice: String(localized: "Task Completion Notices [Timeline Layout]")
        case .autoRollover: String(localized: "Automatic Sections [Timeline Layout]")
        case .todayBriefing: String(localized: "Today Briefings [Timeline Layout]")
        case .activeTaskCard: String(localized: "Active Task Cards [Timeline Layout]")
        case .answeredReceipt: String(localized: "Answered Receipts [Timeline Layout]")
        case .draftSuggestion: String(localized: "Draft Suggestions [Timeline Layout]")
        case .dynamicViewReport: String(localized: "Dynamic View Reports [Timeline Layout]")
        case .compactionRecap: String(localized: "Compaction Recaps [Timeline Layout]")
        case .modeChange: String(localized: "Mode Changes [Timeline Layout]")
        case .deviceHandoff: String(localized: "Device Handoffs [Timeline Layout]")
        case .unknown(let raw): raw
        }
    }

    static func positionTitle(_ position: UIPlacementTimelinePosition) -> String {
        switch position {
        case .inside: String(localized: "Fold in Group [Timeline Layout]")
        case .outside: String(localized: "Show in Timeline [Timeline Layout]")
        case .unknown(let raw): raw
        }
    }

    static func disclosureTitle(_ disclosure: UIPlacementTimelineDisclosure) -> String {
        switch disclosure {
        case .collapsed: String(localized: "Collapsed [Timeline Layout]")
        case .expanded: String(localized: "Expanded [Timeline Layout]")
        case .unknown(let raw): raw
        }
    }

    static func groupingTitle(_ grouping: UIPlacementTimelineGrouping) -> String {
        switch grouping {
        case .adjacent: String(localized: "Adjacent Entries [Timeline Layout]")
        case .sameClass: String(localized: "Same Type [Timeline Layout]")
        case .single: String(localized: "One Per Group [Timeline Layout]")
        case .unknown(let raw): raw
        }
    }

    static func styleTitle(_ style: UIPlacementTimelineStyle) -> String {
        switch style {
        case .compact: String(localized: "Compact [Timeline Layout]")
        case .card: String(localized: "Card [Timeline Layout]")
        case .unknown(let raw): raw
        }
    }

    static func inactiveChoiceTitle(_ kind: UIPlacementReader.TimelineInactiveChoice.Kind) -> String {
        switch kind {
        case .position(let classId, _): classTitle(classId)
        case .initialDisclosure: String(localized: "Initial State [Timeline Layout]")
        case .grouping: String(localized: "Grouping [Timeline Layout]")
        case .style: String(localized: "Style [Timeline Layout]")
        }
    }

    static func inactiveChoiceValue(_ kind: UIPlacementReader.TimelineInactiveChoice.Kind) -> String {
        switch kind {
        case .position(_, let position): positionTitle(position)
        case .initialDisclosure(let disclosure): disclosureTitle(disclosure)
        case .grouping(let grouping): groupingTitle(grouping)
        case .style(let style): styleTitle(style)
        }
    }

    static func scopeTitle(_ scope: UIPlacementScope) -> String {
        switch scope.rawValue {
        case "global": String(localized: "All Devices [Timeline Layout]")
        case "compact": String(localized: "Compact [Timeline Layout]")
        case "regular": String(localized: "Regular [Timeline Layout]")
        case "ios:compact": String(localized: "iPhone [Timeline Layout]")
        case "ios:regular": String(localized: "iPad [Timeline Layout]")
        case "macos:regular": String(localized: "Mac [Timeline Layout]")
        case "web:compact": String(localized: "Web (Compact) [Timeline Layout]")
        case "web:regular": String(localized: "Web (Regular) [Timeline Layout]")
        case "android:compact": String(localized: "Android (Compact) [Timeline Layout]")
        case "android:regular": String(localized: "Android (Regular) [Timeline Layout]")
        case "harmony:compact": String(localized: "HarmonyOS (Compact) [Timeline Layout]")
        case "harmony:regular": String(localized: "HarmonyOS (Regular) [Timeline Layout]")
        default: scope.rawValue
        }
    }

    static func statusEditor(for notice: UIPlacementReader.TimelineTakeoverSession.Notice) -> UIPlacementReader.Editor {
        switch notice {
        case .loading:
            return UIPlacementReader.Editor(status: .loading, visibility: nil, hasOverride: false,
                                            visibilities: [], variants: [], hasVariantOverride: false)
        case .saving:
            return UIPlacementReader.Editor(status: .saving, visibility: nil, hasOverride: false,
                                            visibilities: [], variants: [], hasVariantOverride: false)
        case .legacyHub:
            return UIPlacementReader.Editor(status: .legacyHub, visibility: nil, hasOverride: false,
                                            visibilities: [], variants: [], hasVariantOverride: false)
        case .unavailable:
            return UIPlacementReader.Editor(status: .unavailable, visibility: nil, hasOverride: false,
                                            visibilities: [], variants: [], hasVariantOverride: false)
        case .readOnly:
            return UIPlacementReader.Editor(status: .readOnly, visibility: nil, hasOverride: false,
                                            visibilities: [], variants: [], hasVariantOverride: false)
        case .conflict:
            return UIPlacementReader.Editor(status: .ready, visibility: nil, hasOverride: false,
                                            visibilities: [], variants: [], hasVariantOverride: false,
                                            feedback: .conflict)
        case .saveFailed:
            return UIPlacementReader.Editor(status: .ready, visibility: nil, hasOverride: false,
                                            visibilities: [], variants: [], hasVariantOverride: false,
                                            feedback: .saveFailed)
        case .tooLarge:
            return UIPlacementReader.Editor(status: .ready, visibility: nil, hasOverride: false,
                                            visibilities: [], variants: [], hasVariantOverride: false,
                                            feedback: .tooLarge)
        }
    }

    static func previewLine(for edit: UIPlacementReader.TimelineEdit) -> String {
        switch edit {
        case .setPosition(let classId, let position, _):
            return "\(classTitle(classId)) → \(positionTitle(position))"
        case .setScene(let disclosure, let grouping, _):
            var parts: [String] = []
            if let disclosure {
                parts.append("\(String(localized: "Initial State [Timeline Layout]")) → \(disclosureTitle(disclosure))")
            }
            if let grouping {
                parts.append("\(String(localized: "Grouping [Timeline Layout]")) → \(groupingTitle(grouping))")
            }
            return parts.joined(separator: " · ")
        case .clearOverride(let leaf, let classId, _):
            if let classId {
                return "\(classTitle(classId)) → \(String(localized: "Default"))"
            }
            return "\(leaf.rawValue) → \(String(localized: "Default"))"
        }
    }
}

struct TimelineLayoutEntryRow: View {
    let onOpen: () -> Void

    var body: some View {
        Button {
            openTimelineSettings()
        } label: {
            HStack(spacing: Theme.Space.s) {
                Text("Timeline Folding [Timeline Layout]")
                    .foregroundStyle(Color.primary)
                    .fixedSize(horizontal: false, vertical: true)
                Spacer(minLength: Theme.Space.s)
                ThemedIcon(Theme.Icon.disclosure)
                    .font(Theme.Font.captionStrong)
                    .foregroundStyle(Color(uiColor: .tertiaryLabel))
                    .padding(.trailing, Theme.Space.xxs)
                    .accessibilityHidden(true)
            }
            .contentShape(.rect)
        }
        .accessibilityIdentifier("conversation-layout-timeline")
    }

    private func openTimelineSettings() {
        onOpen()
    }
}

struct TimelineLayoutSettingsSheet: View {
    @Environment(AppModel.self) private var model
    @Environment(\.dismiss) private var dismiss
    let reader: UIPlacementReader
    @State private var pendingTakeover: UIPlacementReader.TimelineTakeoverSession?
    @State private var keepInactiveChoices = UIPlacementReader.TimelineTakeoverSession.defaultKeepInactiveChoices
    @State private var submittingTakeover = false
    @State private var takeoverNotice: UIPlacementReader.TimelineTakeoverSession.Notice?

    private var takeoverGuardStamp: String {
        let state = reader.timelineEditor
        return "\(state.scope.rawValue)|\(state.revision?.rawValue ?? "")|\(state.recommendationDigest ?? "")|\(state.adopted)"
    }

    var body: some View {
        let state = reader.timelineEditor
        NavigationStack {
            SettingsForm {
                statusSection(state: state)
                if state.available {
                    if !state.adopted {
                        Section {
                            VStack(alignment: .leading, spacing: Theme.Space.xxs) {
                                Text("Applies to all assistants [Timeline Layout]")
                                    .font(Theme.Font.bodyStrong)
                                    .foregroundStyle(.primary)
                                    .fixedSize(horizontal: false, vertical: true)
                                Text("Each assistant currently keeps its own folding setting. Your first change adopts a shared timeline layout for all assistants on this hub. [Timeline Layout]")
                                    .font(Theme.Font.caption)
                                    .foregroundStyle(.secondary)
                                    .fixedSize(horizontal: false, vertical: true)
                            }
                            .accessibilityIdentifier("timeline-layout-takeover-notice")
                        }
                    }
                    Section {
                        ForEach(state.entries) { entry in
                            classRow(entry, state: state)
                        }
                    } header: {
                        Text("Fold Into Background Group [Timeline Layout]")
                    } footer: {
                        Text("Failures, pending approvals, unfinished work, and unknown message types always stay visible outside groups. [Timeline Layout]")
                    }
                    if state.disclosures.count > 1 {
                        Section("Initial State [Timeline Layout]") {
                            ForEach(state.disclosures, id: \.self) { choice in
                                choiceRow(title: TimelineLayoutText.disclosureTitle(choice),
                                          selected: state.disclosure == choice,
                                          enabled: state.canEdit,
                                          id: "timeline-scene-disclosure-\(choice.rawValue)") {
                                    changeScene(.setScene(initialDisclosure: choice), state: state)
                                }
                            }
                        }
                    }
                    if state.groupings.count > 1 {
                        Section("Grouping [Timeline Layout]") {
                            ForEach(state.groupings, id: \.self) { choice in
                                choiceRow(title: TimelineLayoutText.groupingTitle(choice),
                                          selected: state.grouping == choice,
                                          enabled: state.canEdit,
                                          id: "timeline-scene-grouping-\(choice.rawValue)") {
                                    changeScene(.setScene(grouping: choice), state: state)
                                }
                            }
                        }
                    }
                    if state.adopted {
                        Section {
                            Button {
                                restore()
                            } label: {
                                Text("Restore Defaults").lineLimit(1)
                            }
                            .disabled(!state.canEdit || !state.hasAnyOverride)
                            .accessibilityIdentifier("timeline-layout-restore")
                        } footer: {
                            LayoutScopeNote()
                        }
                    }
                }
            }
            .themedGroupedPage()
            .navigationTitle(Text("Timeline Folding [Timeline Layout]"))
            .navigationBarTitleDisplayMode(.inline)
            .toolbar {
                ToolbarItem(placement: .cancellationAction) {
                    Button {
                        close()
                    } label: {
                        Text("Done").lineLimit(1)
                    }
                    .disabled(state.status == .saving)
                }
            }
        }
        .sheet(isPresented: Binding(
            get: { pendingTakeover != nil },
            set: { if !$0 { clearPendingTakeover() } }
        )) {
            if let session = pendingTakeover {
                TimelineTakeoverSheet(
                    reader: reader,
                    state: reader.timelineEditor,
                    session: session,
                    keepInactiveChoices: $keepInactiveChoices,
                    submitting: $submittingTakeover,
                    notice: $takeoverNotice
                ) {
                    clearPendingTakeover()
                }
            }
        }
        .onChange(of: takeoverGuardStamp) { _, _ in
            guard let session = pendingTakeover, !submittingTakeover else { return }
            if !session.isStillCurrent(state: reader.timelineEditor) {
                clearPendingTakeover()
            }
        }
        .onDisappear {
            clearPendingTakeover()
        }
        .interactiveDismissDisabled(state.status == .saving || submittingTakeover)
        .presentationDetents([.medium, .large])
        .presentationDragIndicator(.visible)
    }

    private func clearPendingTakeover() {
        pendingTakeover = nil
        submittingTakeover = false
        takeoverNotice = nil
    }

    @ViewBuilder
    private func statusSection(state: UIPlacementReader.TimelineEditorState) -> some View {
        let editor = UIPlacementReader.Editor(
            status: state.status, visibility: nil, hasOverride: state.hasAnyOverride,
            visibilities: [], variants: [], hasVariantOverride: false,
            canRetry: state.canRetry, feedback: state.feedback
        )
        if state.status != .ready || state.feedback != nil {
            Section {
                LayoutPlacementStatus(editor: editor, id: "timeline-layout-status")
                if state.canRetry {
                    Button {
                        retry()
                    } label: {
                        Text("Try Again").lineLimit(1)
                    }
                    .accessibilityIdentifier("timeline-layout-retry")
                }
            }
        }
    }

    private func classRow(_ entry: UIPlacementReader.TimelineEntryState,
                          state: UIPlacementReader.TimelineEditorState) -> some View {
        let folded = entry.position == .inside
        let title = TimelineLayoutText.classTitle(entry.classId)
        let detail = TimelineLayoutText.positionTitle(entry.position)
        return Button {
            setFolded(entry.classId, !folded, state: state)
        } label: {
            HStack(spacing: Theme.Space.s) {
                VStack(alignment: .leading, spacing: Theme.Space.xxs) {
                    Text(verbatim: title)
                        .foregroundStyle(Color.primary)
                        .fixedSize(horizontal: false, vertical: true)
                    Text(verbatim: detail)
                        .font(Theme.Font.caption)
                        .foregroundStyle(.secondary)
                        .fixedSize(horizontal: false, vertical: true)
                }
                Spacer(minLength: Theme.Space.s)
                ThemedIcon(folded ? Theme.Icon.checkedBox : Theme.Icon.uncheckedBox)
                    .foregroundStyle(folded ? Theme.accent : .secondary)
                    .accessibilityHidden(true)
            }
            .tapTargetHeight()
            .contentShape(.rect)
        }
        .buttonStyle(.plain)
        .disabled(!state.canEdit)
        .accessibilityLabel(Text(verbatim: title))
        .accessibilityValue(Text(verbatim: detail))
        .accessibilityAddTraits(folded ? .isSelected : [])
        .accessibilityIdentifier("timeline-class-\(entry.classId.rawValue)")
    }

    private func choiceRow(title: String, selected: Bool, enabled: Bool, id: String,
                           onSelect: @escaping () -> Void) -> some View {
        Button {
            onSelect()
        } label: {
            HStack(spacing: Theme.Space.s) {
                Text(verbatim: title)
                    .foregroundStyle(Color.primary)
                    .fixedSize(horizontal: false, vertical: true)
                Spacer(minLength: Theme.Space.s)
                ThemedIcon(selected ? Theme.Icon.checkedBox : Theme.Icon.uncheckedBox)
                    .foregroundStyle(selected ? Theme.accent : .secondary)
                    .accessibilityHidden(true)
            }
            .tapTargetHeight()
            .contentShape(.rect)
        }
        .buttonStyle(.plain)
        .disabled(!enabled)
        .accessibilityLabel(Text(verbatim: title))
        .accessibilityAddTraits(selected ? .isSelected : [])
        .accessibilityIdentifier(id)
    }

    private func setFolded(_ classId: UIPlacementTimelineClassID, _ folded: Bool,
                           state: UIPlacementReader.TimelineEditorState) {
        submit([.setPosition(classId, folded ? .inside : .outside)], state: state)
    }

    private func changeScene(_ edit: UIPlacementReader.TimelineEdit, state: UIPlacementReader.TimelineEditorState) {
        submit([edit], state: state)
    }

    private func restore() {
        guard model.hub?.uiPlacementEditor === reader else { return }
        Task { _ = await reader.restoreTimelineDefaults() }
    }

    private func retry() {
        reader.retry()
    }

    private func close() {
        dismiss()
    }

    private func submit(_ edits: [UIPlacementReader.TimelineEdit],
                        state: UIPlacementReader.TimelineEditorState) {
        guard model.hub?.uiPlacementEditor === reader, state.canEdit else { return }
        if !state.adopted {
            keepInactiveChoices = UIPlacementReader.TimelineTakeoverSession.defaultKeepInactiveChoices
            takeoverNotice = nil
            pendingTakeover = UIPlacementReader.TimelineTakeoverSession.open(from: state, edits: edits)
            return
        }
        Task {
            guard model.hub?.uiPlacementEditor === reader else { return }
            _ = await reader.editTimeline(edits)
        }
    }
}

private struct TimelineTakeoverSheet: View {
    @Environment(AppModel.self) private var model
    let reader: UIPlacementReader
    let state: UIPlacementReader.TimelineEditorState
    let session: UIPlacementReader.TimelineTakeoverSession
    @Binding var keepInactiveChoices: Bool
    @Binding var submitting: Bool
    @Binding var notice: UIPlacementReader.TimelineTakeoverSession.Notice?
    let onDismiss: () -> Void

    var body: some View {
        NavigationStack {
            SettingsForm {
                if let notice {
                    Section {
                        LayoutPlacementStatus(
                            editor: TimelineLayoutText.statusEditor(for: notice),
                            id: "timeline-takeover-notice"
                        )
                    }
                }
                Section {
                    VStack(alignment: .leading, spacing: Theme.Space.xs) {
                        Text("Applies to all assistants [Timeline Layout]")
                            .font(Theme.Font.bodyStrong)
                            .foregroundStyle(.primary)
                            .fixedSize(horizontal: false, vertical: true)
                        Text("Enabling shared timeline folding replaces each assistant's separate folding setting with one shared layout across all assistants on this hub. [Timeline Layout]")
                            .font(Theme.Font.secondary)
                            .foregroundStyle(.secondary)
                            .fixedSize(horizontal: false, vertical: true)
                    }
                    .accessibilityIdentifier("timeline-takeover-all-assistants")
                }
                Section("Planned Change [Timeline Layout]") {
                    ForEach(Array(session.edits.enumerated()), id: \.offset) { _, edit in
                        Text(verbatim: TimelineLayoutText.previewLine(for: edit))
                            .fixedSize(horizontal: false, vertical: true)
                    }
                }
                if state.hasInactiveChoices {
                    Section {
                        inactiveChoiceToggle
                        ForEach(state.inactiveChoices) { choice in
                            HStack(spacing: Theme.Space.s) {
                                VStack(alignment: .leading, spacing: Theme.Space.xxs) {
                                    Text(verbatim: TimelineLayoutText.inactiveChoiceTitle(choice.kind))
                                        .fixedSize(horizontal: false, vertical: true)
                                    Text(verbatim: TimelineLayoutText.scopeTitle(choice.scope))
                                        .font(Theme.Font.caption)
                                        .foregroundStyle(.secondary)
                                        .fixedSize(horizontal: false, vertical: true)
                                }
                                Spacer(minLength: Theme.Space.s)
                                Text(verbatim: TimelineLayoutText.inactiveChoiceValue(choice.kind))
                                    .font(Theme.Font.caption)
                                    .foregroundStyle(.secondary)
                            }
                        }
                        if state.unknownInactiveChoiceCount > 0 {
                            Text(String(localized: "Other settings (\(state.unknownInactiveChoiceCount)) [Timeline Layout]"))
                                .font(Theme.Font.caption)
                                .foregroundStyle(.secondary)
                                .accessibilityIdentifier("timeline-takeover-unknown-inactive")
                        }
                    } header: {
                        Text("Previous Inactive Choices [Timeline Layout]")
                    } footer: {
                        Text("These choices were saved earlier before shared timeline folding was active. Turn on to keep them. [Timeline Layout]")
                    }
                }
                Section {
                    Button {
                        confirm()
                    } label: {
                        HStack(spacing: Theme.Space.s) {
                            Text("Apply to All Assistants [Timeline Layout]").lineLimit(1)
                            if submitting || state.status == .saving { RowProgress() }
                        }
                    }
                    .disabled(submitting || state.status == .saving || !state.canEdit)
                    .accessibilityIdentifier("timeline-takeover-confirm")
                }
            }
            .themedGroupedPage()
            .navigationTitle(Text("Shared Timeline Folding [Timeline Layout]"))
            .navigationBarTitleDisplayMode(.inline)
            .toolbar {
                ToolbarItem(placement: .cancellationAction) {
                    Button {
                        cancel()
                    } label: {
                        Text("Cancel").lineLimit(1)
                    }
                    .disabled(submitting || state.status == .saving)
                }
            }
        }
        .interactiveDismissDisabled(submitting || state.status == .saving)
        .presentationDetents([.medium, .large])
        .presentationDragIndicator(.visible)
    }

    private var inactiveChoiceToggle: some View {
        Button {
            setKeepInactiveChoices(!keepInactiveChoices)
        } label: {
            HStack(spacing: Theme.Space.s) {
                Text("Keep previous choices [Timeline Layout]")
                    .foregroundStyle(Color.primary)
                    .fixedSize(horizontal: false, vertical: true)
                Spacer(minLength: Theme.Space.s)
                ThemedIcon(keepInactiveChoices ? Theme.Icon.checkedBox : Theme.Icon.uncheckedBox)
                    .foregroundStyle(keepInactiveChoices ? Theme.accent : .secondary)
                    .accessibilityHidden(true)
            }
            .tapTargetHeight()
            .contentShape(.rect)
        }
        .buttonStyle(.plain)
        .disabled(submitting || state.status == .saving)
        .accessibilityAddTraits(keepInactiveChoices ? .isSelected : [])
        .accessibilityIdentifier("timeline-takeover-keep-inactive")
    }

    private func setKeepInactiveChoices(_ keep: Bool) {
        keepInactiveChoices = keep
    }

    private func cancel() {
        onDismiss()
    }

    private func confirm() {
        guard !submitting, model.hub?.uiPlacementEditor === reader else { return }
        let liveState = reader.timelineEditor
        guard session.isStillCurrent(state: liveState) else {
            onDismiss()
            return
        }
        guard liveState.canEdit else {
            notice = UIPlacementReader.TimelineTakeoverSession.notice(
                for: liveState.status, feedback: liveState.feedback, outcome: nil
            )
            return
        }
        let keep: Bool? = liveState.hasInactiveChoices ? keepInactiveChoices : nil
        submitting = true
        notice = nil
        Task {
            let outcome = await reader.editTimeline(session.edits, keepInactiveChoices: keep)
            submitting = false
            switch session.resolveOutcome(outcome, latestState: reader.timelineEditor) {
            case .close:
                onDismiss()
            case .keepOpen(let nextNotice):
                notice = nextNotice
            }
        }
    }
}
#endif
