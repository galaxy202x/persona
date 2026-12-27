#if os(iOS)
import PersonaModuleAPI
import PersonaWire
import SwiftUI

/// Localized names and before/after values for server-computed `UIPlacementPlan` previews.
enum LayoutRecommendationText {
    static func regionTitle(_ id: UIPlacementRegionID) -> String {
        if id == ConversationHeaderPlacement.region.id { return String(localized: "Conversation Header") }
        if id == MessageFooterPlacement.region.id { return String(localized: "Message Actions") }
        if id == MessageProcessBlock.regionID { return String(localized: "Message Blocks & Order") }
        if id == ComposerActionPlacement.region.id { return String(localized: "Composer Tools") }
        if id == PhoneTabPlacement.region.id { return String(localized: "iPhone Tab Bar") }
        if id == AgyAccountsPlacement.region.id { return String(localized: "Account Menu [Interface Layout]") }
        if let region = SecondaryPlacementRegion(rawValue: id.rawValue) {
            return String(localized: region.title)
        }
        return String(localized: "Layout [Interface Layout]")
    }

    static func entryTitle(_ id: UIPlacementID, in regionId: UIPlacementRegionID) -> String {
        if regionId == ConversationHeaderPlacement.region.id,
           let action = ConversationHeaderPlacement(rawValue: id.rawValue) {
            return String(localized: action.title)
        }
        if regionId == MessageFooterPlacement.region.id,
           let action = MessageFooterPlacement(rawValue: id.rawValue) {
            return String(localized: action.title)
        }
        if regionId == ComposerActionPlacement.region.id,
           let action = ComposerActionPlacement(rawValue: id.rawValue) {
            return String(localized: action.title)
        }
        if regionId == MessageProcessBlock.regionID,
           let block = MessageProcessBlock(rawValue: id.rawValue) {
            return String(localized: block.title)
        }
        if regionId == PhoneTabPlacement.region.id, id == PhoneTabPlacement.messages {
            return String(localized: "Messages [Quote Views 4da199]")
        }
        if regionId == AgyAccountsPlacement.region.id, id == AgyAccountsPlacement.manageAccounts.id {
            return String(localized: "Manage Accounts [Interface Layout]")
        }
        if let region = SecondaryPlacementRegion(rawValue: regionId.rawValue),
           let action = region.rows.first(where: { $0.id == id }) {
            return String(localized: action.title)
        }
        return String(localized: "Setting [Interface Layout]")
    }

    static func title(_ change: UIPlacementPlanChange) -> String {
        if let entryId = change.id {
            return entryTitle(entryId, in: change.regionId)
        }
        switch change.leaf {
        case .order: return String(localized: "Order")
        case .limit: return String(localized: "Visible Items Limit")
        case .variant: return String(localized: "Appearance [Interface Layout]")
        case .indent: return String(localized: "List Indentation")
        default: return String(localized: "Layout [Interface Layout]")
        }
    }

    static func fieldLabel(_ change: UIPlacementPlanChange) -> String? {
        guard change.id != nil else { return nil }
        switch change.leaf {
        case .slot: return String(localized: "Placement")
        case .entryVariant: return String(localized: "Appearance [Interface Layout]")
        case .order: return String(localized: "Order")
        default: return nil
        }
    }

    static func valueText(_ value: UIPlacementPlanValue?, leaf: UIPlacementLeaf,
                          regionId: UIPlacementRegionID, entryId: UIPlacementID?) -> String {
        guard let value else {
            switch leaf {
            case .binding: return String(localized: "Not Added")
            case .limit: return String(localized: "Unlimited")
            default: return String(localized: "Default")
            }
        }
        if let visibility = value.visibility {
            switch visibility {
            case .pinned: return String(localized: "Shown [Sidebar Visibility]")
            case .more: return String(localized: "More")
            case .hidden: return String(localized: "Hidden [Sidebar Visibility]")
            case .unknown: return String(localized: "Default")
            }
        }
        if let slot = value.slot {
            switch slot.rawValue {
            case "in-composer", "in-composer-left", "in-composer-right": return String(localized: "Composer Row")
            case "bottom-bar": return String(localized: "Bottom Bar")
            default: return String(localized: "Custom")
            }
        }
        if let entryVariant = value.entryVariant {
            if entryId == ComposerActionPlacement.model.id {
                switch entryVariant.rawValue {
                case "full": return String(localized: "Name and Effort")
                case "compact": return String(localized: "Icon Only")
                default: break
                }
            }
            return String(localized: "Custom")
        }
        if let variant = value.variant {
            return leaf == .variant ? variant.rawValue : String(localized: "Custom")
        }
        if let order = value.order {
            if order.isEmpty { return String(localized: "Default") }
            return order.map { entryTitle($0, in: regionId) }.joined(separator: " · ")
        }
        if let limit = value.limit {
            return limit == 0 ? String(localized: "Unlimited") : String(localized: "\(limit) items")
        }
        if let indent = value.indent {
            let anchor = indent.anchor.map(anchorText) ?? String(localized: "Default")
            return "\(indent.headingUnits ?? 0) / \(indent.rowUnits ?? 0) · \(anchor)"
        }
        return String(localized: "Default")
    }

    private static func anchorText(_ anchor: UIPlacementIndentAnchor) -> String {
        switch anchor {
        case .disclosure: return String(localized: "Disclosure")
        case .dot: return String(localized: "Status Dot")
        case .unknown: return String(localized: "Default")
        }
    }

    static func diff(_ change: UIPlacementPlanChange) -> String {
        let before = valueText(change.current, leaf: change.leaf, regionId: change.regionId, entryId: change.id)
        let after = valueText(change.target, leaf: change.leaf, regionId: change.regionId, entryId: change.id)
        return "\(before) → \(after)"
    }

    static func timelineDiff(_ change: UIPlacementTimelinePlanChange) -> String {
        let before = change.current.map(TimelineLayoutText.positionTitle) ?? String(localized: "Default")
        let after = TimelineLayoutText.positionTitle(change.target)
        return "\(before) → \(after)"
    }
}

private struct LayoutRecommendationChangeLabel: View {
    let title: String
    let field: String?
    let diff: String
    let selected: Bool
    let customized: Bool

    var body: some View {
        HStack(alignment: .top, spacing: Theme.Space.s) {
            ThemedIcon(selected ? Theme.Icon.checkedBox : Theme.Icon.uncheckedBox)
                .foregroundStyle(selected ? Theme.positive : Color.secondary)
                .accessibilityHidden(true)
            VStack(alignment: .leading, spacing: Theme.Space.xxs) {
                HStack(alignment: .firstTextBaseline, spacing: Theme.Space.s) {
                    Text(title)
                        .font(Theme.Font.body)
                        .foregroundStyle(.primary)
                        .fixedSize(horizontal: false, vertical: true)
                    if customized {
                        Chip(text: String(localized: "Customized"),
                             look: .tint(Theme.caution.opacity(0.14), text: Theme.cautionText), compact: true)
                    }
                }
                ViewThatFits(in: .horizontal) {
                    HStack(spacing: Theme.Space.xs) {
                        if let field {
                            Text(field).font(Theme.Font.captionStrong).foregroundStyle(.secondary)
                        }
                        Text(verbatim: diff).font(Theme.Font.caption).foregroundStyle(.secondary)
                    }
                    VStack(alignment: .leading, spacing: Theme.Space.xxs) {
                        if let field {
                            Text(field).font(Theme.Font.captionStrong).foregroundStyle(.secondary)
                        }
                        Text(verbatim: diff).font(Theme.Font.caption).foregroundStyle(.secondary)
                    }
                }
                .fixedSize(horizontal: false, vertical: true)
            }
        }
        .frame(maxWidth: .infinity, alignment: .leading)
        .contentShape(.rect)
    }
}

/// Grouped preview and atomic `apply_plan` adoption sheet backed by the server's diff plan.
struct LayoutRecommendationSheet: View {
    @Environment(AppModel.self) private var model
    @Environment(\.dismiss) private var dismiss
    let reader: UIPlacementReader
    @State private var selection: Set<String> = []
    @State private var selectionKey = ""

    var body: some View {
        let plan = reader.recommendationPlan
        let key = plan.map { "\($0.revision.rawValue)|\($0.planDigest)" } ?? ""
        let chosen = plan.map { selectionKey == key ? selection : $0.defaultSelection } ?? []
        let editor = reader.editor()
        NavigationStack {
            SettingsForm {
                Section {
                    Text("Only checked changes are applied together. You can undo this update afterward.")
                        .font(Theme.Font.caption)
                        .foregroundStyle(.secondary)
                        .fixedSize(horizontal: false, vertical: true)
                    LayoutPlacementStatus(editor: editor, id: "layout-recommendation-sheet-status")
                    if editor.canRetry {
                        Button("Try Again") { reader.retry() }
                            .accessibilityIdentifier("layout-recommendation-sheet-retry")
                    } else if editor.status == .ready, plan == nil {
                        if reader.recommendationPlanStatus == .loading {
                            HStack(spacing: Theme.Space.s) {
                                RowProgress()
                                Text("Loading layout…").font(Theme.Font.label).foregroundStyle(.secondary)
                            }
                            .accessibilityIdentifier("layout-recommendation-plan-loading")
                        } else if reader.recommendationPlanStatus == .failed {
                            Text("Couldn't load recommended layout updates.")
                                .font(Theme.Font.label)
                                .foregroundStyle(.secondary)
                                .accessibilityIdentifier("layout-recommendation-plan-failed")
                            Button("Try Again") { retry() }
                                .accessibilityIdentifier("layout-recommendation-plan-retry")
                        }
                    }
                }
                if let plan {
                    ForEach(plan.regions) { region in
                        Section {
                            ForEach(region.safeChanges, id: \.key) { change in
                                row(change, selected: chosen.contains(change.key), enabled: editor.status == .ready,
                                    key: key, current: chosen)
                            }
                            if !region.customChanges.isEmpty {
                                Text("Your Custom Settings (Unchecked to Keep)")
                                    .font(Theme.Font.captionStrong)
                                    .foregroundStyle(.secondary)
                                ForEach(region.customChanges, id: \.key) { change in
                                    row(change, selected: chosen.contains(change.key), enabled: editor.status == .ready,
                                        key: key, current: chosen)
                                }
                            }
                        } header: {
                            Text(LayoutRecommendationText.regionTitle(region.regionId))
                        }
                    }
                    if !plan.timelineChangesList.isEmpty {
                        Section {
                            ForEach(plan.safeTimelineChanges, id: \.key) { change in
                                timelineRow(change, selected: chosen.contains(change.key),
                                            enabled: editor.status == .ready, key: key, current: chosen)
                            }
                            if !plan.customTimelineChanges.isEmpty {
                                Text("Your Custom Settings (Unchecked to Keep)")
                                    .font(Theme.Font.captionStrong)
                                    .foregroundStyle(.secondary)
                                ForEach(plan.customTimelineChanges, id: \.key) { change in
                                    timelineRow(change, selected: chosen.contains(change.key),
                                                enabled: editor.status == .ready, key: key, current: chosen)
                                }
                            }
                        } header: {
                            Text("Timeline Folding [Timeline Layout]")
                        }
                    }
                }
            }
            .themedGroupedPage()
            .navigationTitle(Text("Recommended Layout Updates"))
            .navigationBarTitleDisplayMode(.inline)
            .toolbar {
                SheetClose(id: "layout-recommendation-close", disabled: editor.status == .saving) {
                    dismiss()
                }
                SheetConfirm(id: "layout-recommendation-confirm",
                             name: String(localized: "Apply Updates"),
                             disabled: plan == nil || chosen.isEmpty || editor.status != .ready,
                             busy: editor.status == .saving) {
                    apply(selection: chosen)
                }
            }
        }
        .interactiveDismissDisabled(editor.status == .saving)
        .presentationDetents([.medium, .large])
        .presentationDragIndicator(.visible)
    }

    private func row(_ change: UIPlacementPlanChange, selected: Bool, enabled: Bool,
                     key: String, current: Set<String>) -> some View {
        let title = LayoutRecommendationText.title(change)
        let field = LayoutRecommendationText.fieldLabel(change)
        let diff = LayoutRecommendationText.diff(change)
        return Button {
            toggleChangeSelection(change.key, key: key, current: current)
        } label: {
            LayoutRecommendationChangeLabel(
                title: title, field: field, diff: diff, selected: selected,
                customized: !change.defaultSelected)
        }
        .buttonStyle(.plain)
        .disabled(!enabled)
        .accessibilityLabel(Text(title))
        .accessibilityValue(Text(verbatim: diff))
        .accessibilityAddTraits(selected ? .isSelected : [])
        .accessibilityIdentifier("layout-recommendation-change-\(change.key)")
    }

    private func timelineRow(_ change: UIPlacementTimelinePlanChange, selected: Bool, enabled: Bool,
                             key: String, current: Set<String>) -> some View {
        let title = TimelineLayoutText.classTitle(change.classId)
        let diff = LayoutRecommendationText.timelineDiff(change)
        return Button {
            toggleTimelineSelection(change.key, key: key, current: current)
        } label: {
            LayoutRecommendationChangeLabel(
                title: title, field: nil, diff: diff, selected: selected,
                customized: !change.defaultSelected)
        }
        .buttonStyle(.plain)
        .disabled(!enabled)
        .accessibilityLabel(Text(verbatim: title))
        .accessibilityValue(Text(verbatim: diff))
        .accessibilityAddTraits(selected ? .isSelected : [])
        .accessibilityIdentifier("layout-recommendation-timeline-\(change.key)")
    }

    private func toggleChangeSelection(_ id: String, key: String, current: Set<String>) {
        updateSelection(id, selected: !current.contains(id), key: key, current: current)
    }

    private func toggleTimelineSelection(_ id: String, key: String, current: Set<String>) {
        updateSelection(id, selected: !current.contains(id), key: key, current: current)
    }

    private func updateSelection(_ id: String, selected: Bool, key: String, current: Set<String>) {
        var next = current
        if selected { next.insert(id) } else { next.remove(id) }
        selection = next
        selectionKey = key
        Haptics.tap()
    }

    private func apply(selection: Set<String>) {
        guard model.hub?.uiPlacementEditor === reader else { return }
        Task {
            let outcome = await reader.applyRecommendationUpdate(selecting: selection)
            switch outcome {
            case .applied, .noChange:
                dismiss()
            case .conflict, .failed, .readOnly, .unavailable:
                break
            }
        }
    }

    private func retry() {
        reader.retryRecommendationPlan()
    }
}
#endif
