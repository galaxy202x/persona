/// The scope each Apple host uses when evaluating accepted placements.
public enum AppleUIPlacementScope: String, CaseIterable, Sendable {
    case iPhone = "ios:compact"
    case iPad = "ios:regular"
    case mac = "macos:regular"

    private var host: String {
        switch self {
        case .iPhone, .iPad: "ios"
        case .mac: "macos"
        }
    }

    public var wireHost: UIPlacementHost {
        switch self {
        case .iPhone, .iPad: .ios
        case .mac: .macos
        }
    }

    fileprivate var layers: [UIPlacementScope] {
        [UIPlacementScope("global"), UIPlacementScope(self == .iPhone ? "compact" : "regular"), UIPlacementScope(rawValue)]
    }

    fileprivate func implements(_ entry: UIPlacementEntry) -> Bool {
        entry.binding?.hosts.contains(host) == true
    }

    fileprivate func buckets(_ sheet: [UIPlacementBucket], in region: UIPlacementRegionID) -> [UIPlacementBucket] {
        layers.compactMap { layer in sheet.first { $0.scope == layer && $0.regionId == region } }
    }
}

/// What the native host has registered for a region. Open IDs on the wire cannot create native controls.
public struct UIPlacementRegion: Sendable {
    public let id: UIPlacementRegionID
    public let entries: Set<UIPlacementID>
    public let variants: Set<UIPlacementVariantID>
    let entryVariants: [UIPlacementID: Set<UIPlacementEntryVariantID>]
    let defaultOrder: [UIPlacementID]
    let protectedEntries: Set<UIPlacementID>
    public let released: [UIPlacementResolvedEntry]
    public let defaultCountRule: UIPlacementCountRule
    private let acceptsEntry: @Sendable (UIPlacementID) -> Bool

    public init(id: UIPlacementRegionID, entries: Set<UIPlacementID>, variants: Set<UIPlacementVariantID> = [],
                entryVariants: [UIPlacementID: Set<UIPlacementEntryVariantID>] = [:],
                released: [UIPlacementResolvedEntry] = [],
                defaultCountRule: UIPlacementCountRule = .none) {
        self.id = id
        self.entries = entries
        self.variants = variants
        self.entryVariants = entryVariants
        defaultOrder = []
        protectedEntries = []
        self.released = released
        self.defaultCountRule = defaultCountRule
        acceptsEntry = { entries.contains($0) }
    }

    public init(id: UIPlacementRegionID, defaultOrder: [UIPlacementID], protectedEntries: Set<UIPlacementID>,
                released: [UIPlacementResolvedEntry] = [],
                defaultCountRule: UIPlacementCountRule = .none) {
        self.id = id
        self.defaultOrder = defaultOrder
        self.protectedEntries = protectedEntries
        let entries = Set(defaultOrder)
        self.entries = entries
        variants = []
        entryVariants = [:]
        self.released = released
        self.defaultCountRule = defaultCountRule
        acceptsEntry = { entries.contains($0) }
    }

    init(id: UIPlacementRegionID, acceptsEntry: @escaping @Sendable (UIPlacementID) -> Bool) {
        self.id = id
        entries = []
        variants = []
        entryVariants = [:]
        defaultOrder = []
        protectedEntries = []
        released = []
        defaultCountRule = .none
        self.acceptsEntry = acceptsEntry
    }

    func contains(_ id: UIPlacementID) -> Bool { acceptsEntry(id) }
}

/// A host's projection of one region. The accepted sheets determine placement. The recommendation only
/// supplies current availability, so a new entry, host binding or default cannot change a frozen layout.
public struct UIPlacementProjection: Equatable, Sendable {
    public struct Entry: Equatable, Sendable {
        public let id: UIPlacementID
        public let visibility: UIPlacementVisibility
        public let group: String?
        public let slot: UIPlacementSlotID?
        public let variant: UIPlacementEntryVariantID?
        public let deviceVisibility: UIPlacementVisibility?
        public let source: UIPlacementResolvedSource?

        public init(id: UIPlacementID, visibility: UIPlacementVisibility, group: String? = nil,
                    slot: UIPlacementSlotID? = nil, variant: UIPlacementEntryVariantID? = nil,
                    deviceVisibility: UIPlacementVisibility? = nil,
                    source: UIPlacementResolvedSource? = nil) {
            self.id = id
            self.visibility = visibility
            self.group = group
            self.slot = slot
            self.variant = variant
            self.deviceVisibility = deviceVisibility
            self.source = source
        }
    }

    public let entries: [Entry]
    /// Exact-scope declarations also cover recommended entries awaiting adoption.
    public let entryChoices: [UIPlacementEntryChoices]
    public let pinnedDeviceEntries: [UIPlacementID]
    public let limit: Int?
    public let variant: UIPlacementVariantID?
    public let countRule: UIPlacementCountRule?
    public let indent: UIPlacementIndent?
    public let mount: UIPlacementMountID?

    public func visibility(of id: UIPlacementID) -> UIPlacementVisibility? {
        entries.first { $0.id == id }?.visibility
    }

    /// The explicit visibility choice written for this device scope.
    public func deviceVisibility(of id: UIPlacementID) -> UIPlacementVisibility? {
        entries.first { $0.id == id }?.deviceVisibility
    }

    /// Consumes a server-resolved region (`resolved`) directly without re-running inheritance or ordering.
    public init(resolved: UIPlacementResolvedBucket, layout: UIPlacementLayout? = nil,
                recommendation: UIPlacementRecommendation? = nil,
                scope: AppleUIPlacementScope, region: UIPlacementRegion, entryPresentation: Bool = true) {
        entryChoices = entryPresentation ? (recommendation?.entryChoices ?? []).filter {
            $0.scope.rawValue == scope.rawValue && $0.regionId == region.id
        } : []
        let localOverrides = layout.map {
            Self.combine(scope.buckets($0.overrides, in: region.id).filter { $0.scope.rawValue == scope.rawValue })
        } ?? []
        let bindingGroups: [UIPlacementID: String] = recommendation.map { rec in
            Dictionary(
                Self.combine(scope.buckets(rec.baseline, in: region.id)).compactMap { entry in
                    entry.binding?.group.map { (entry.id, $0) }
                },
                uniquingKeysWith: { _, newer in newer }
            )
        } ?? [:]
        entries = resolved.entries.compactMap { entry in
            guard region.contains(entry.id) else { return nil }
            if case .unknown = entry.visibility { return nil }
            let deviceVisibility = localOverrides.first { $0.id == entry.id }?.visibility
            return Entry(
                id: entry.id,
                visibility: region.protectedEntries.contains(entry.id) ? .pinned : entry.visibility,
                group: bindingGroups[entry.id],
                slot: entryPresentation ? entry.slot : nil,
                variant: entryPresentation ? entry.variant : nil,
                deviceVisibility: deviceVisibility,
                source: entry.source
            )
        }
        pinnedDeviceEntries = entries.compactMap { $0.deviceVisibility == .pinned ? $0.id : nil }
        limit = resolved.limit
        variant = resolved.variant.flatMap { region.variants.isEmpty || region.variants.contains($0) ? $0 : nil }
        countRule = resolved.countRule
        indent = resolved.indent
        mount = resolved.mount
    }

    /// Offline and legacy-server fallback: merges a region's released constants with an optional `effective` bucket
    /// when server `resolved` is absent. Unadopted entries keep their released order and visibility; adopted bound
    /// entries permute only within their own occupied slots, and unbound dormant choices never activate.
    public static func mergeReleasedWithEffective(
        released: [UIPlacementResolvedEntry],
        effective: UIPlacementBucket?,
        overrides: [UIPlacementBucket] = [],
        scope: AppleUIPlacementScope,
        region: UIPlacementRegion,
        countRule: UIPlacementCountRule? = nil,
        entryPresentation: Bool = true
    ) -> UIPlacementResolvedBucket {
        let overrideIDs = Set(Self.combine(overrides).compactMap { entry -> UIPlacementID? in
            (entry.visibility != nil || entry.slot != nil || entry.variant != nil) ? entry.id : nil
        })
        let boundEffective = (effective?.entries ?? []).filter { entry in
            region.contains(entry.id) && scope.implements(entry)
        }
        let boundByID = Dictionary(uniqueKeysWithValues: boundEffective.map { ($0.id, $0) })

        var baseOrder: [UIPlacementID] = []
        var mergedByID: [UIPlacementID: UIPlacementResolvedEntry] = [:]
        for item in released where region.contains(item.id) {
            if mergedByID[item.id] == nil { baseOrder.append(item.id) }
            if let eff = boundByID[item.id] {
                let visibility: UIPlacementVisibility
                if let v = eff.visibility, case .unknown = v {
                    visibility = item.visibility
                } else {
                    visibility = eff.visibility ?? item.visibility
                }
                mergedByID[item.id] = UIPlacementResolvedEntry(
                    id: item.id,
                    visibility: region.protectedEntries.contains(item.id) ? .pinned : visibility,
                    slot: entryPresentation ? (eff.slot ?? item.slot) : nil,
                    variant: entryPresentation ? (eff.variant ?? item.variant) : nil,
                    source: overrideIDs.contains(item.id) ? .override : .adopted
                )
            } else {
                mergedByID[item.id] = UIPlacementResolvedEntry(
                    id: item.id,
                    visibility: region.protectedEntries.contains(item.id) ? .pinned : item.visibility,
                    slot: entryPresentation ? item.slot : nil,
                    variant: entryPresentation ? item.variant : nil,
                    source: .released
                )
            }
        }
        for eff in boundEffective where mergedByID[eff.id] == nil {
            guard let visibility = eff.visibility else { continue }
            if case .unknown = visibility { continue }
            baseOrder.append(eff.id)
            mergedByID[eff.id] = UIPlacementResolvedEntry(
                id: eff.id,
                visibility: region.protectedEntries.contains(eff.id) ? .pinned : visibility,
                slot: entryPresentation ? eff.slot : nil,
                variant: entryPresentation ? eff.variant : nil,
                source: overrideIDs.contains(eff.id) ? .override : .adopted
            )
        }

        // Permute only positions occupied by bound effective entries; unadopted released entries stay in place.
        let adoptedRankingSource = (effective?.order?.isEmpty == false ? effective?.order : nil) ?? boundEffective.map(\.id)
        var seen = Set<UIPlacementID>()
        let rankedAdopted = adoptedRankingSource.filter { boundByID[$0] != nil && seen.insert($0).inserted }
        if !rankedAdopted.isEmpty {
            let participating = Set(rankedAdopted)
            var next = rankedAdopted.makeIterator()
            for idx in baseOrder.indices where participating.contains(baseOrder[idx]) {
                if let replacement = next.next() { baseOrder[idx] = replacement }
            }
        }

        return UIPlacementResolvedBucket(
            scope: UIPlacementScope(scope.rawValue),
            regionId: region.id,
            mount: nil,
            countRule: countRule ?? region.defaultCountRule,
            limit: effective?.limit,
            variant: effective?.variant,
            indent: effective?.indent,
            entries: baseOrder.compactMap { mergedByID[$0] }
        )
    }

    /// Builds a scoped `UIPlacementBucket` from `layout`'s baseline + overrides when the server omitted `effective`
    /// (for example on a PATCH receipt immediate preview or an older Hub).
    static func effectiveBucket(from layout: UIPlacementLayout, scope: AppleUIPlacementScope,
                                region: UIPlacementRegion) -> UIPlacementBucket {
        let accepted = scope.buckets(layout.baseline, in: region.id) + scope.buckets(layout.overrides, in: region.id)
        let entries = Self.combine(accepted)
        return UIPlacementBucket(
            scope: UIPlacementScope(scope.rawValue),
            regionId: region.id,
            entries: entries,
            order: entries.map(\.id),
            limit: accepted.reversed().lazy.compactMap(\.limit).first,
            variant: accepted.reversed().lazy.compactMap(\.variant).first,
            indent: accepted.reversed().lazy.compactMap(\.indent).first
        )
    }

    public init(layout: UIPlacementLayout, recommendation: UIPlacementRecommendation,
                scope: AppleUIPlacementScope, region: UIPlacementRegion, entryPresentation: Bool = true) {
        entryChoices = entryPresentation ? (recommendation.entryChoices ?? []).filter {
            $0.scope.rawValue == scope.rawValue && $0.regionId == region.id
        } : []
        let overrides = scope.buckets(layout.overrides, in: region.id)
        let accepted = scope.buckets(layout.baseline, in: region.id) + overrides
        let local = Self.combine(overrides.filter { $0.scope.rawValue == scope.rawValue })
        let available = Set(Self.combine(scope.buckets(recommendation.baseline, in: region.id)).filter(scope.implements).map(\.id))
        entries = Self.combine(accepted).compactMap { entry in
            guard region.contains(entry.id), available.contains(entry.id), scope.implements(entry),
                  let visibility = entry.visibility else { return nil }
            if case .unknown = visibility { return nil }
            let deviceVisibility = local.first { $0.id == entry.id }?.visibility
            return Entry(id: entry.id, visibility: region.protectedEntries.contains(entry.id) ? .pinned : visibility,
                         group: entry.binding?.group, slot: entryPresentation ? entry.slot : nil,
                         variant: entryPresentation ? entry.variant : nil, deviceVisibility: deviceVisibility)
        }
        pinnedDeviceEntries = entries.compactMap { $0.deviceVisibility == .pinned ? $0.id : nil }
        limit = accepted.reversed().lazy.compactMap(\.limit).first
        variant = accepted.reversed().lazy.compactMap(\.variant).first(where: region.variants.contains)
        countRule = region.defaultCountRule
        indent = accepted.reversed().lazy.compactMap(\.indent).first
        mount = nil
    }

    struct EditEntry: Equatable, Sendable {
        let requiresAdoption: Bool
        let requiresOrderAdoption: Bool
        let hasOverride: Bool
        let hasOrderOverride: Bool
        let visibilities: [UIPlacementVisibility]
        let variants: [UIPlacementEntryVariantID]
        let hasVariantOverride: Bool
    }

    func editEntries(layout: UIPlacementLayout, recommendation: UIPlacementRecommendation,
                     scope: AppleUIPlacementScope, region: UIPlacementRegion) -> [UIPlacementID: EditEntry] {
        let overrides = scope.buckets(layout.overrides, in: region.id)
        let effective = Self.combine(scope.buckets(layout.baseline, in: region.id) + overrides)
        let accepted = Set(effective.filter(scope.implements).map(\.id))
        let named = Set(effective.map(\.id))
        let local = overrides.first { $0.scope.rawValue == scope.rawValue }
        let available = Self.combine(scope.buckets(recommendation.baseline, in: region.id))
        var entries: [UIPlacementID: EditEntry] = [:]
        for entry in available where region.contains(entry.id) && scope.implements(entry) {
            let device = local?.entries?.first { $0.id == entry.id }
            if case .unknown? = device?.visibility { continue }
            let requiresAdoption = !accepted.contains(entry.id)
            if requiresAdoption && recommendation.digest.isEmpty { continue }
            let supported = region.entryVariants[entry.id] ?? []
            let choices = entryChoices.first { $0.id == entry.id }
            let variants = choices?.variants?.filter(supported.contains) ?? []
            let visibilities = choices?.visibilities?.filter(UIPlacementVisibility.all.contains) ?? UIPlacementVisibility.all
            entries[entry.id] = EditEntry(requiresAdoption: requiresAdoption,
                                         requiresOrderAdoption: !named.contains(entry.id),
                                         hasOverride: device?.visibility != nil,
                                         hasOrderOverride: !region.defaultOrder.isEmpty && local?.order?.contains(entry.id) == true,
                                         visibilities: visibilities, variants: variants, hasVariantOverride: device?.variant.map(variants.contains) == true)
        }
        return entries
    }

    /// Match the shared placement spec: merge leaves, then permute only positions occupied by each order's IDs.
    /// Order-only members can be named before the narrower layer that supplies their binding.
    fileprivate static func combine(_ layers: [UIPlacementBucket]) -> [UIPlacementEntry] {
        var byID: [UIPlacementID: UIPlacementEntry] = [:]
        var order: [UIPlacementID] = []
        for layer in layers {
            for entry in layer.entries ?? [] {
                if byID[entry.id] == nil { order.append(entry.id) }
                var value = byID[entry.id] ?? UIPlacementEntry(id: entry.id)
                if let binding = entry.binding { value.binding = binding }
                if let visibility = entry.visibility { value.visibility = visibility }
                if let slot = entry.slot { value.slot = slot }
                if let variant = entry.variant { value.variant = variant }
                byID[entry.id] = value
            }
        }
        for layer in layers {
            for id in layer.order ?? [] where byID[id] == nil {
                order.append(id)
                byID[id] = UIPlacementEntry(id: id)
            }
        }
        for layer in layers {
            guard let ranked = layer.order, !ranked.isEmpty else { continue }
            var members = Set<UIPlacementID>()
            var reordered = ranked.filter { members.insert($0).inserted }.makeIterator()
            for i in order.indices where members.contains(order[i]) {
                if let id = reordered.next() { order[i] = id }
            }
        }
        return order.compactMap { byID[$0] }
    }
}

public extension UIPlacementPresetID {
    /// The first built-in curated layout preset (`compact_focus`), matching the Hub's `CompactFocusPresetID`.
    static let compactFocus = UIPlacementPresetID("compact_focus")
}

/// Pure presentation grouping of server-computed `UIPlacementPlanChange` rows within one region.
public struct UIPlacementPlanRegionGroup: Equatable, Identifiable, Sendable {
    public var id: UIPlacementRegionID { regionId }
    public let regionId: UIPlacementRegionID
    public let changes: [UIPlacementPlanChange]

    public var safeChanges: [UIPlacementPlanChange] { changes.filter(\.defaultSelected) }
    public var overrideChanges: [UIPlacementPlanChange] { changes.filter { $0.state == .overrides } }
    public var dormantChanges: [UIPlacementPlanChange] { changes.filter { $0.state == .dormant } }
    public var customChanges: [UIPlacementPlanChange] { changes.filter { !$0.defaultSelected } }
}

public extension UIPlacementPlanChange {
    /// Server-computed `new` and `update` changes are checked by default; `overrides` and `dormant` require explicit opt-in.
    var defaultSelected: Bool {
        state == .new || state == .update
    }

    var overwritesUserOverride: Bool {
        state == .overrides
    }

    var isDormantChoice: Bool {
        state == .dormant
    }

    var isGlobalWrite: Bool {
        writeScope == UIPlacementScope("global")
    }
}

public extension UIPlacementTimelinePlanChange {
    var defaultSelected: Bool {
        state == .new || state == .update
    }

    var overwritesUserOverride: Bool {
        state == .overrides
    }

    var isDormantChoice: Bool {
        state == .dormant
    }

    var isGlobalWrite: Bool {
        writeScope == UIPlacementScope("global")
    }
}

public extension UIPlacementPlan {
    var timelineChangesList: [UIPlacementTimelinePlanChange] {
        timelineChanges ?? []
    }

    var safeTimelineChanges: [UIPlacementTimelinePlanChange] {
        timelineChangesList.filter(\.defaultSelected)
    }

    var customTimelineChanges: [UIPlacementTimelinePlanChange] {
        timelineChangesList.filter { !$0.defaultSelected }
    }

    var hasAnyChanges: Bool {
        !changes.isEmpty || !timelineChangesList.isEmpty
    }

    var totalChangeCount: Int {
        changes.count + timelineChangesList.count
    }

    func containsKey(_ key: String) -> Bool {
        changes.contains { $0.key == key } || timelineChangesList.contains { $0.key == key }
    }

    /// Opaque keys checked by default (`new` and `update` states). Clients never parse or construct keys.
    var defaultSelection: Set<String> {
        var keys = Set(changes.filter(\.defaultSelected).map(\.key))
        for change in timelineChanges ?? [] where change.defaultSelected {
            keys.insert(change.key)
        }
        return keys
    }

    var safeCount: Int {
        changes.count(where: \.defaultSelected) + (timelineChanges?.count(where: \.defaultSelected) ?? 0)
    }

    var overrideCount: Int {
        changes.count(where: \.overwritesUserOverride) + (timelineChanges?.count(where: \.overwritesUserOverride) ?? 0)
    }

    var dormantCount: Int {
        changes.count(where: \.isDormantChoice) + (timelineChanges?.count(where: \.isDormantChoice) ?? 0)
    }

    var globalChangeCount: Int {
        changes.count(where: \.isGlobalWrite) + (timelineChanges?.count(where: \.isGlobalWrite) ?? 0)
    }

    /// Preserves the server's region and change ordering for preview presentation.
    var regions: [UIPlacementPlanRegionGroup] {
        var order: [UIPlacementRegionID] = []
        var grouped: [UIPlacementRegionID: [UIPlacementPlanChange]] = [:]
        for change in changes {
            if grouped[change.regionId] == nil { order.append(change.regionId) }
            grouped[change.regionId, default: []].append(change)
        }
        return order.map { UIPlacementPlanRegionGroup(regionId: $0, changes: grouped[$0] ?? []) }
    }

    /// Selects opaque server keys in server order across placement and timeline changes without parsing or rewriting keys.
    func selectedKeys(from selection: Set<String>) -> [String] {
        var seen = Set<String>()
        var result: [String] = []
        for change in changes where selection.contains(change.key) && seen.insert(change.key).inserted {
            result.append(change.key)
        }
        for change in timelineChanges ?? [] where selection.contains(change.key) && seen.insert(change.key).inserted {
            result.append(change.key)
        }
        return result
    }

    /// Drops changes this client cannot display (unknown regions, unknown entries, unknown leaves, and unknown
    /// timeline classes/positions) and strips unknown entry IDs from order changes while keeping `owner`,
    /// `revision`, `scope`, `source`, `planDigest`, and every kept change's opaque `key` verbatim.
    func filteringDisplayable(regions: [UIPlacementRegion]) -> UIPlacementPlan {
        let byID = Dictionary(regions.map { ($0.id, $0) }, uniquingKeysWith: { first, _ in first })
        let filteredChanges = changes.compactMap { change -> UIPlacementPlanChange? in
            guard let region = byID[change.regionId] else { return nil }
            if case .unknown = change.leaf { return nil }
            if let entryId = change.id, !region.contains(entryId) { return nil }
            guard change.leaf == .order else { return change }
            var filtered = change
            if let currentOrder = filtered.current?.order {
                filtered.current?.order = currentOrder.filter { region.contains($0) }
            }
            if let targetOrder = filtered.target.order {
                let keptTarget = targetOrder.filter { region.contains($0) }
                guard !keptTarget.isEmpty else { return nil }
                filtered.target.order = keptTarget
            }
            return filtered
        }
        let filteredTimeline = timelineChanges?.filter { change in
            if case .unknown = change.classId { return false }
            if case .unknown = change.target { return false }
            return true
        }
        return UIPlacementPlan(
            owner: owner,
            revision: revision,
            scope: scope,
            source: source,
            planDigest: planDigest,
            changes: filteredChanges,
            timelineChanges: filteredTimeline
        )
    }
}
